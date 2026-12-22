package prices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Quote is one source's current price for one stock: its last trade, or a
// stand-in the source gives for it, and when it was.
type Quote struct {
	Symbol string
	Price  money.Price
	// At is when the price was: the source's own time for it.
	At time.Time
}

// Quoter is a source of current prices, the run-price interface: each
// scheduled run asks the primary and cross-check sources for a current price
// of every stock its strategy holds or watches. Tiingo and Twelve Data
// implement it; a crypto source can too (task 012).
type Quoter interface {
	// Name is the source's short name, as Source.Name.
	Name() string
	// Quote returns the stock's current price. A source with no price for
	// the stock returns an error wrapping ErrNoData.
	Quote(ctx context.Context, symbol string) (Quote, error)
}

// MaxQuoteAge is how old a quote may be when a run checks it and still count as
// current. An older one, such as a source's last regular-session price at
// an overnight run, is stale: the stock gets no signals that run.
const MaxQuoteAge = 15 * time.Minute

// RunStatus is one stock's cross-check at one run, as stored in
// run_prices.status.
type RunStatus string

// The run statuses.
const (
	// RunAgreed: both sources gave a current price within the tolerance;
	// the run uses the primary's.
	RunAgreed RunStatus = "agreed"
	// RunMissing: a source gave no price.
	RunMissing RunStatus = "missing"
	// RunStale: a source's price was older than MaxQuoteAge at the run.
	RunStale RunStatus = "stale"
	// RunDisagreed: the two differ by more than the tolerance. A held
	// stock's disagreement halts trading with cause price_disagreement.
	RunDisagreed RunStatus = "disagreed"
)

// RunCheck is one stock's cross-check at one run.
type RunCheck struct {
	Symbol string
	Held   bool
	Status RunStatus
	// Primary and Check are each source's price, nil when it gave none.
	Primary, Check *money.Price
	// Halt is set exactly when a held stock's sources disagreed.
	Halt bool
	// Detail says what differed, was missing or was stale.
	Detail string
}

// RunPrices is the cross-check of one strategy's run.
type RunPrices struct {
	Strategy string
	// Date is the run's trading date and At the instant it was due.
	Date          time.Time
	At            time.Time
	PrimarySource string
	CheckSource   string
	Checks        []RunCheck
}

// Agreed returns each stock's checked price: the primary's, for every stock
// whose sources agreed.
func (r *RunPrices) Agreed() map[string]money.Price {
	out := map[string]money.Price{}
	for _, c := range r.Checks {
		if c.Status == RunAgreed {
			out[c.Symbol] = *c.Primary
		}
	}
	return out
}

// Excluded reports whether symbol gets no signals at the run: its sources
// did not agree on a current price.
func (r *RunPrices) Excluded(symbol string) bool {
	for _, c := range r.Checks {
		if c.Symbol == symbol {
			return c.Status != RunAgreed
		}
	}
	return true
}

// HaltSymbols lists the held stocks whose sources disagreed.
func (r *RunPrices) HaltSymbols() []string {
	var out []string
	for _, c := range r.Checks {
		if c.Halt {
			out = append(out, c.Symbol)
		}
	}
	return out
}

// Evidence is a price halt's evidence: the run, and each held stock whose
// sources disagreed with what differed.
func (r *RunPrices) Evidence() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Price check for %s's run at %s ET (%s against %s): the sources disagree on a stock you hold.",
		r.Strategy, r.At.In(clock.Eastern).Format("2006-01-02 15:04"), r.PrimarySource, r.CheckSource)
	for _, c := range r.Checks {
		if c.Halt {
			fmt.Fprintf(&b, " %s: %s.", c.Symbol, strings.TrimSuffix(c.Detail, "."))
		}
	}
	return b.String()
}

// RunChecker asks both sources for a current price of each stock at a
// scheduled run, cross-checks them and records the outcome in run_prices.
type RunChecker struct {
	Primary Quoter
	Check   Quoter
	Clock   clock.Clock
	Store   *store.Store
	Log     *slog.Logger
}

// CheckRun cross-checks the stocks' current prices for strategy's run due
// at at, on trading date date. A run already checked (a failed run tried
// again) reads its recorded prices instead of asking again, so it works on
// the same inputs. A source failing is recorded, not returned: the stock is
// missing. CheckRun returns an error only for a malformed stock list or
// tolerance, the context ending, or a database failure.
func (c *RunChecker) CheckRun(ctx context.Context, strategy string, date, at time.Time, stocks Stocks, tolerance config.Decimal) (*RunPrices, error) {
	if c.Primary == nil || c.Check == nil || c.Clock == nil || c.Store == nil {
		return nil, errors.New("prices: the run checker needs both sources, a clock and a store")
	}
	pName, cName := c.Primary.Name(), c.Check.Name()
	if pName == cName {
		return nil, fmt.Errorf("prices: the primary and cross-check sources are both %q", pName)
	}
	tol, err := toleranceOf(tolerance)
	if err != nil {
		return nil, err
	}
	held, symbols, err := symbolList(stocks, true)
	if err != nil {
		return nil, err
	}
	run := &RunPrices{Strategy: strategy, Date: clock.DateOf(date), At: at, PrimarySource: pName, CheckSource: cName}
	recorded, err := LoadRun(ctx, c.Store.Reader(), strategy, at)
	if err != nil {
		return nil, err
	}
	if len(recorded.Checks) > 0 {
		return recorded, nil
	}
	for _, sym := range symbols {
		p, pErr := c.Primary.Quote(ctx, sym)
		q, cErr := c.Check.Quote(ctx, sym)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		run.Checks = append(run.Checks, judge(sym, held[sym], c.Clock.Now(), p, pErr, q, cErr, tol, pName, cName))
	}
	if err := c.write(ctx, run); err != nil {
		return nil, err
	}
	c.log(ctx, run)
	return run, nil
}

// judge cross-checks one stock's two quotes at a run, checked at now: a
// run caught up late uses prices current when it runs.
func judge(sym string, held bool, now time.Time, p Quote, pErr error, q Quote, cErr error, tol decimal.Decimal, pName, cName string) RunCheck {
	rc := RunCheck{Symbol: sym, Held: held}
	if pErr == nil {
		rc.Primary = &p.Price
	}
	if cErr == nil {
		rc.Check = &q.Price
	}
	var parts []string
	if pErr != nil {
		parts = append(parts, pName+": "+pErr.Error())
	}
	if cErr != nil {
		parts = append(parts, cName+": "+cErr.Error())
	}
	if len(parts) > 0 {
		rc.Status, rc.Detail = RunMissing, strings.Join(parts, "; ")
		return rc
	}
	for _, s := range []struct {
		name string
		q    Quote
	}{{pName, p}, {cName, q}} {
		if age := now.Sub(s.q.At); age > MaxQuoteAge {
			parts = append(parts, fmt.Sprintf("%s's price %s is from %s ET, %s before the check",
				s.name, s.q.Price, s.q.At.In(clock.Eastern).Format("2006-01-02 15:04"), age.Round(time.Minute)))
		}
	}
	if len(parts) > 0 {
		rc.Status, rc.Detail = RunStale, "not current: "+strings.Join(parts, "; ")
		return rc
	}
	pd, cd := p.Price.Decimal(), q.Price.Decimal()
	// |p - c| > tol × p, kept as a product so nothing is divided.
	if pd.Sub(cd).Abs().Cmp(tol.Mul(pd)) > 0 {
		rc.Status = RunDisagreed
		rc.Detail = fmt.Sprintf("sources differ by more than %s: %s %s, %s %s", tol, pName, p.Price, cName, q.Price)
		rc.Halt = held
		return rc
	}
	rc.Status = RunAgreed
	return rc
}

func (c *RunChecker) write(ctx context.Context, r *RunPrices) (err error) {
	tx, err := c.Store.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("prices: starting the write: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	now := store.FormatTime(c.Clock.Now())
	price := func(p *money.Price) any {
		if p == nil {
			return nil
		}
		return *p
	}
	for _, rc := range r.Checks {
		if _, err = tx.ExecContext(ctx, `INSERT INTO run_prices (strategy, trading_date, run_at, symbol, primary_source,
			primary_price, check_source, check_price, status, detail, held, recorded_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Strategy, store.FormatDate(r.Date), store.FormatTime(r.At), rc.Symbol, r.PrimarySource, price(rc.Primary),
			r.CheckSource, price(rc.Check), string(rc.Status), rc.Detail, boolInt(rc.Held), now); err != nil {
			return fmt.Errorf("prices: recording %s's run price for %s: %w", r.Strategy, rc.Symbol, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("prices: committing the run prices: %w", err)
	}
	return nil
}

func (c *RunChecker) log(ctx context.Context, r *RunPrices) {
	if c.Log == nil {
		return
	}
	log := c.Log.With("strategy", r.Strategy, "trading_date", store.FormatDate(r.Date),
		"slot", r.At.In(clock.Eastern).Format("15:04"))
	agreed := 0
	for _, rc := range r.Checks {
		switch rc.Status {
		case RunAgreed:
			agreed++
		case RunDisagreed:
			log.WarnContext(ctx, "run price disagreement", "symbol", rc.Symbol, "reason", rc.Detail)
		default:
			log.WarnContext(ctx, "run price not usable", "symbol", rc.Symbol, "reason", rc.Detail)
		}
	}
	log.InfoContext(ctx, "run prices checked", "reason",
		fmt.Sprintf("%d of %d stocks agreed between %s and %s", agreed, len(r.Checks), r.PrimarySource, r.CheckSource))
}

// LoadRun reads a run's recorded prices; Checks is empty when the run has
// none.
func LoadRun(ctx context.Context, q Querier, strategy string, at time.Time) (*RunPrices, error) {
	rows, err := q.QueryContext(ctx, `SELECT trading_date, symbol, primary_source, primary_price, check_source, check_price,
		status, detail, held FROM run_prices WHERE strategy = ? AND run_at = ? ORDER BY symbol`, strategy, store.FormatTime(at))
	if err != nil {
		return nil, fmt.Errorf("prices: reading run prices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	r := &RunPrices{Strategy: strategy, At: at}
	for rows.Next() {
		var (
			date, status string
			pp, cp       sql.NullString
			held         int64
			rc           RunCheck
		)
		if err := rows.Scan(&date, &rc.Symbol, &r.PrimarySource, &pp, &r.CheckSource, &cp, &status, &rc.Detail, &held); err != nil {
			return nil, fmt.Errorf("prices: reading run prices: %w", err)
		}
		if r.Date, err = time.ParseInLocation(clock.DateLayout, date, clock.Eastern); err != nil {
			return nil, fmt.Errorf("prices: reading run prices: %w", err)
		}
		for _, f := range []struct {
			text sql.NullString
			to   **money.Price
		}{{pp, &rc.Primary}, {cp, &rc.Check}} {
			if f.text.Valid {
				p, err := money.ParsePrice(f.text.String)
				if err != nil {
					return nil, fmt.Errorf("prices: reading run prices: %w", err)
				}
				*f.to = &p
			}
		}
		rc.Status, rc.Held = RunStatus(status), held == 1
		rc.Halt = rc.Held && rc.Status == RunDisagreed
		r.Checks = append(r.Checks, rc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("prices: reading run prices: %w", err)
	}
	slices.SortFunc(r.Checks, func(a, b RunCheck) int { return strings.Compare(a.Symbol, b.Symbol) })
	return r, nil
}

// LatestRunDate is the trading date of strategy's newest run at or before at
// that checked prices, midnight Eastern, or the zero time when none has.
func LatestRunDate(ctx context.Context, q Querier, strategy string, at time.Time) (time.Time, error) {
	rows, err := q.QueryContext(ctx, `SELECT trading_date FROM run_prices WHERE strategy = ? AND run_at <= ?
		ORDER BY run_at DESC LIMIT 1`, strategy, store.FormatTime(at))
	if err != nil {
		return time.Time{}, fmt.Errorf("prices: reading the latest run's date: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var d time.Time
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return time.Time{}, fmt.Errorf("prices: reading the latest run's date: %w", err)
		}
		if d, err = time.ParseInLocation(clock.DateLayout, text, clock.Eastern); err != nil {
			return time.Time{}, fmt.Errorf("prices: reading the latest run's date: %w", err)
		}
	}
	return d, rows.Err()
}

// LatestRunPrices reads each stock's newest agreed run price recorded for
// strategy at or before at, for a preview of a scheduled order.
func LatestRunPrices(ctx context.Context, q Querier, strategy string, at time.Time) (map[string]money.Price, error) {
	rows, err := q.QueryContext(ctx, `SELECT symbol, primary_price FROM run_prices AS r
		WHERE strategy = ? AND status = 'agreed' AND run_at <= ?
		  AND run_at = (SELECT max(run_at) FROM run_prices WHERE strategy = r.strategy AND symbol = r.symbol
		                AND status = 'agreed' AND run_at <= ?)`, strategy, store.FormatTime(at), store.FormatTime(at))
	if err != nil {
		return nil, fmt.Errorf("prices: reading run prices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]money.Price{}
	for rows.Next() {
		var sym, text string
		if err := rows.Scan(&sym, &text); err != nil {
			return nil, fmt.Errorf("prices: reading run prices: %w", err)
		}
		p, err := money.ParsePrice(text)
		if err != nil {
			return nil, fmt.Errorf("prices: reading run prices: %w", err)
		}
		out[sym] = p
	}
	return out, rows.Err()
}

var (
	_ Quoter = (*Tiingo)(nil)
	_ Quoter = (*TwelveData)(nil)
)
