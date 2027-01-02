package proposal

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/notify"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/rebalance"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/rules"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// Config is what a Proposer needs. Every field is required.
type Config struct {
	Store    *store.Store
	Clock    clock.Clock
	Calendar *clock.Calendar
	// Strategy is the strategy file loaded and validated at start-up.
	Strategy *config.Strategy
	// Checker is the risk check, risk.Standard{} outside tests.
	Checker risk.Checker
	// Switch is the stop switch: every order move goes through its
	// OrderError, so an illegal transition halts trading.
	Switch *halt.Switch
	// Notifier says when buys are waiting. Pass notify.Nowhere when
	// notifications are off, never nil.
	Notifier notify.Notifier
	// BrokerHealthy says whether the broker adapter is answering, for the
	// risk check's preview. The check is run again just before sending.
	BrokerHealthy func(context.Context) bool
	// Mode is the trading mode, paper or live. It picks which standing
	// approval applies, so the order and the alert say whether it goes out
	// unless declined or waits (limits.Automatic).
	Mode   config.Mode
	Logger *slog.Logger
}

// Proposer makes orders from signals and expires the ones left unapproved.
type Proposer struct {
	cfg    Config
	margin decimal.Decimal
	policy money.QuantityPolicy
	defs   map[string]strategyRules
}

type strategyRules struct {
	set    rules.Set
	market clock.Market
}

// New checks cfg and parses the strategies' rules.
func New(cfg Config) (*Proposer, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("proposal: no store")
	case cfg.Clock == nil:
		return nil, errors.New("proposal: no clock")
	case cfg.Calendar == nil:
		return nil, errors.New("proposal: no calendar")
	case cfg.Strategy == nil:
		return nil, errors.New("proposal: no strategy file")
	case cfg.Checker == nil:
		return nil, errors.New("proposal: no risk check")
	case cfg.Switch == nil:
		return nil, errors.New("proposal: no stop switch")
	case cfg.Notifier == nil:
		return nil, errors.New("proposal: no notifier; pass notify.Nowhere when notifications are off")
	case cfg.BrokerHealthy == nil:
		return nil, errors.New("proposal: no broker health")
	case cfg.Mode != config.ModePaper && cfg.Mode != config.ModeLive:
		return nil, fmt.Errorf("proposal: the trading mode is %q, not paper or live", cfg.Mode)
	case cfg.Logger == nil:
		return nil, errors.New("proposal: no logger")
	}
	margin, err := decimal.NewFromString(cfg.Strategy.Limits.BuyLimitMargin.String())
	if err != nil {
		return nil, fmt.Errorf("proposal: buy_limit_margin %q: %w", cfg.Strategy.Limits.BuyLimitMargin, err)
	}
	p := &Proposer{cfg: cfg, margin: margin, policy: money.PolicyFor(cfg.Strategy.Limits.FractionalShares),
		defs: map[string]strategyRules{}}
	for _, def := range cfg.Strategy.Strategies {
		set, err := rules.ParseSet(def)
		if err != nil {
			return nil, err
		}
		p.defs[def.Name] = strategyRules{set: set, market: def.Market()}
	}
	return p, nil
}

// Day is one trading date's proposal.
type Day struct {
	// Date is the trading date whose signals become orders; only its Eastern
	// calendar date is read.
	Date time.Time
	// CatchUp is true when the run is for a date whose own day has gone: no
	// buy or add is proposed.
	CatchUp bool
	// Holdings and Cash are what the rules ran with: the holdings and cash
	// in force at the date's first after-close attempt. Cash is nil when no
	// cash reading had been recorded.
	Holdings holdings.Set
	Cash     *holdings.Cash
	// Rebalance is the rebalance under way, as rebalance.Continue left it,
	// or nil. Its orders go with the signals' ones.
	Rebalance *rebalance.Status
}

// Result says what a proposal did.
type Result struct {
	// Session is the trading date the orders are for.
	Session time.Time
	// Waiting counts the new orders waiting for approval, and BuysWaiting
	// the buys and adds among them.
	Waiting, BuysWaiting int
	// Automatic counts those of Waiting that go out at their send unless you
	// decline them.
	Automatic int
	// Protective counts the new protective sells, approved at once.
	Protective int
	// Blocked counts the new orders the risk check refused.
	Blocked int
	// Existing counts signals an earlier run had already made orders for.
	Existing int
	// Skipped says, for each signal that made no order, why.
	Skipped []string
	// RebalanceLeft is true when the step a rebalance is at, selling or
	// topping up, may have more to do at a later run.
	RebalanceLeft bool
}

// plan is one order to make, before it is created.
type plan struct {
	order orders.New
	risk  risk.Order
	// rebalance is the rebalance it is for, or 0.
	rebalance int64
}

// Propose turns the date's recorded signals into orders for the next
// session. It is safe to run again for the same date: orders already made
// are found by key and left as they are.
func (p *Proposer) Propose(ctx context.Context, d Day) (Result, error) {
	date := clock.DateOf(d.Date)
	sessionDate, err := p.cfg.Calendar.NextTradingDay(date)
	if err != nil {
		return Result{}, err
	}
	session, err := p.cfg.Calendar.Session(sessionDate)
	if err != nil {
		return Result{}, err
	}
	res := Result{Session: sessionDate}
	log := p.cfg.Logger.With("trading_date", sessionDate.Format(clock.DateLayout))

	in, err := p.read(ctx, date, d)
	if err != nil {
		return res, err
	}
	if len(in.signals) == 0 && d.Rebalance == nil {
		log.Info("no orders proposed", "reason", "no signals were recorded for "+date.Format(clock.DateLayout))
		return res, nil
	}

	now := p.cfg.Clock.Now()
	opened := !now.Before(session.Open)
	var plans []plan
	for _, s := range in.signals {
		pl, why, err := p.plan(ctx, s, in, sessionDate)
		switch {
		case err != nil:
			return res, err
		case why == "" && s.Kind.Side() == signals.SideBuy && d.CatchUp:
			why = "this run is catching up a date whose day has gone, so it proposes no buy"
		case why == "" && s.Kind != signals.KindStopSell && opened:
			why = "the session of " + sessionDate.Format(clock.DateLayout) + " has already opened"
		}
		if why != "" {
			res.Skipped = append(res.Skipped, s.Symbol+" "+string(s.Kind)+": "+why)
			log.Info("no order for a signal", "strategy", s.Strategy, "symbol", s.Symbol,
				"signal", string(s.Kind), "order_key", s.Key, "reason", why)
			continue
		}
		plans = append(plans, pl)
	}
	if d.Rebalance != nil && !opened {
		more, left, err := p.rebalance(ctx, log, d, in, plans, sessionDate)
		if err != nil {
			return res, err
		}
		plans, res.RebalanceLeft = append(plans, more...), left
	} else if d.Rebalance != nil {
		res.RebalanceLeft = true // the next run on time looks again
	}
	return p.commit(ctx, log, res, plans, in, sessionDate, now)
}

// commit creates the planned orders, runs the risk check's preview on each
// and moves it on, then logs them and says when buys are waiting.
func (p *Proposer) commit(ctx context.Context, log *slog.Logger, res Result, plans []plan, in *inputs,
	sessionDate, now time.Time) (Result, error) {
	healthy := p.cfg.BrokerHealthy(ctx)
	// Sells go before buys, protective sells first, as the back-tester
	// works them; otherwise the signals' own order is kept.
	slices.SortStableFunc(plans, func(a, b plan) int { return cmp.Compare(rank(a.order.Kind), rank(b.order.Kind)) })

	var made []orders.Order
	autoBuys := 0
	err := orders.Update(ctx, p.cfg.Store, func(tx *sql.Tx) error {
		made, autoBuys = made[:0], 0
		res.Waiting, res.BuysWaiting, res.Automatic, res.Protective, res.Blocked, res.Existing = 0, 0, 0, 0, 0, 0
		auto, err := limits.ReadAutomatic(ctx, tx)
		if err != nil {
			return err
		}
		sw, err := halt.Active(ctx, tx)
		if err != nil {
			return err
		}
		// The limits in force: the file's, tightened from the phone app.
		lim, err := limits.Effective(ctx, tx, p.cfg.Strategy)
		if err != nil {
			return err
		}
		own, err := limits.StrategiesInForce(ctx, tx, p.cfg.Strategy)
		if err != nil {
			return err
		}
		// The watchlist in force: the file's, plus the phone's additions.
		watched, err := limits.Watchlist(ctx, tx, p.cfg.Strategy)
		if err != nil {
			return err
		}
		// You may have stopped the rebalance since its orders were planned.
		moving := false
		if i := slices.IndexFunc(plans, func(pl plan) bool { return pl.rebalance != 0 }); i >= 0 {
			if moving, err = rebalance.Running(ctx, tx, plans[i].rebalance); err != nil {
				return err
			}
		}
		for _, pl := range plans {
			if pl.rebalance != 0 && !moving {
				continue
			}
			o, created, err := orders.Create(ctx, tx, pl.order, orders.Proposer, now)
			if err != nil {
				return err
			}
			if !created {
				res.Existing++
				continue
			}
			if pl.rebalance != 0 {
				if err := rebalance.Link(ctx, tx, pl.rebalance, o.ID); err != nil {
					return err
				}
			}
			day, err := orders.ForDate(ctx, tx, sessionDate)
			if err != nil {
				return err
			}
			stopped, err := orders.CoinsStoppedOn(ctx, tx, sessionDate)
			if err != nil {
				return err
			}
			snap := p.snapshot(now, in, lim, own, watched, sw, healthy, dayOrders(append(day, stopped...), o.ID, in.closes))
			v := p.cfg.Checker.Check(pl.risk, snap)
			ch := orders.Change{Actor: orders.Risk, Verdict: v.String(), At: now}
			switch {
			case !v.Passed():
				ch.To, ch.Reason = orders.Blocked, v.Reason()
				if ch.Reason == "" {
					ch.Reason = "The risk check did not pass the order."
				}
				res.Blocked++
			case o.Protective():
				ch.To, ch.Reason = orders.Approved, "The risk check passed. A protective sell goes without approval."
				res.Protective++
			default:
				ch.To, ch.Reason = orders.AwaitingApproval, "The risk check passed. It waits for your approval."
				res.Waiting++
				if o.Side == signals.SideBuy {
					res.BuysWaiting++
				}
				if auto.For(p.cfg.Strategy, p.cfg.Mode, o.Strategy) {
					ch.Reason = "The risk check passed. It goes out at its send unless you decline it."
					res.Automatic++
					if o.Side == signals.SideBuy {
						autoBuys++
					}
				}
			}
			if o, err = orders.Move(ctx, tx, o.ID, ch); err != nil {
				return err
			}
			made = append(made, o)
		}
		return nil
	})
	if err = p.cfg.Switch.OrderError(ctx, err); err != nil {
		return res, err
	}

	for _, o := range made {
		decision := "allowed"
		if o.State == orders.Blocked {
			decision = "blocked"
		}
		attrs := []any{"strategy", o.Strategy, "symbol", o.Symbol, "signal", string(o.Kind), "side", string(o.Side),
			"order_key", o.Key, "quantity", o.Quantity, "state", string(o.State), "decision", decision}
		if o.Price != nil {
			attrs = append(attrs, "price", *o.Price)
		}
		log.Info("order proposed", attrs...)
	}
	log.Info("orders proposed", "reason", fmt.Sprintf(
		"%d waiting for approval (%d buys), %d of them going out unless declined, %d protective sells approved, %d blocked, %d already proposed, %d signals made no order",
		res.Waiting, res.BuysWaiting, res.Automatic, res.Protective, res.Blocked, res.Existing, len(res.Skipped)))

	if n := res.BuysWaiting - autoBuys; n > 0 {
		if err := p.cfg.Notifier.Notify(ctx, notify.BuysWaiting(n)); err != nil {
			log.Warn("waiting buys not notified", "reason", err.Error())
		}
	}
	// A sell that goes without a tap is said too, not only a buy.
	if res.Automatic > 0 {
		if err := p.cfg.Notifier.Notify(ctx, notify.OrdersGoing(res.Automatic)); err != nil {
			log.Warn("orders going out not notified", "reason", err.Error())
		}
	}
	return res, nil
}

// rank orders kinds: protective sells, exits, trims, then buys and adds.
func rank(k signals.Kind) int {
	switch k {
	case signals.KindStopSell:
		return 0
	case signals.KindSell:
		return 1
	case signals.KindTrim:
		return 2
	default:
		return 3
	}
}

// inputs is what a proposal reads besides the orders.
type inputs struct {
	signals []signals.Signal
	stops   map[string]*money.Price          // "strategy\x00symbol" → the stop rules' stop
	closes  map[string]money.Price           // the date's checked closes
	prior   map[string]money.Price           // the closes of the trading day before
	primary string                           // the date's primary price source
	held    map[string]money.Quantity        // the account's shares, for the risk check
	books   holdings.Books                   // each strategy's book, for sizing sells
	bought  map[string]map[string][]risk.Lot // each strategy's coins bought since prior
	paused  map[string]string                // each paused strategy's reason
	lists   map[string][]string              // each strategy's own stocks, for a rebalance's top-ups
	cash    money.Money
	date    time.Time
	// run is set for a scheduled run's proposal: closes are then the run's
	// checked prices.
	run *runInfo
}

// runInfo is the scheduled run a proposal is for.
type runInfo struct {
	at, sendAt time.Time
}

// bookValue is a strategy's capital for sizing: its book's cash plus its
// shares at the date's closes. why says why the book could not be valued,
// with a zero value.
func (in *inputs) bookValue(strategy string) (v money.Money, why string) {
	v = in.books.CashOf(strategy)
	var unpriced []string
	for _, h := range in.books.Holdings(strategy) {
		c, ok := in.closes[h.Symbol]
		if !ok {
			unpriced = append(unpriced, h.Symbol)
			continue
		}
		v = v.Add(h.Value(c))
	}
	if len(unpriced) > 0 {
		return money.Money{}, fmt.Sprintf("%s's book could not be valued: no agreed close for %v", strategy, unpriced)
	}
	return v, ""
}

func stopKey(strategy, symbol string) string { return strategy + "\x00" + symbol }

func (p *Proposer) read(ctx context.Context, date time.Time, d Day) (*inputs, error) {
	q := p.cfg.Store.Reader()
	in := &inputs{date: date, stops: map[string]*money.Price{}, closes: map[string]money.Price{},
		held: map[string]money.Quantity{}, lists: map[string][]string{}}
	for _, def := range p.cfg.Strategy.Strategies {
		in.lists[def.Name] = def.Stocks
	}
	all, err := signals.Load(ctx, q, date)
	if err != nil {
		return nil, err
	}
	// A scheduled strategy's signals become orders at its own runs.
	for _, sig := range all {
		if !p.scheduled(sig.Strategy) {
			in.signals = append(in.signals, sig)
		}
	}
	if len(in.signals) == 0 && d.Rebalance == nil {
		return in, nil
	}
	sugg, err := signals.LoadSuggestions(ctx, q, date)
	if err != nil {
		return nil, err
	}
	for _, s := range sugg {
		in.stops[stopKey(s.Strategy, s.Symbol)] = s.Stop
	}
	day, err := prices.LoadDay(ctx, q, date)
	if err != nil {
		return nil, err
	}
	if !day.Usable {
		return nil, fmt.Errorf("proposal: the prices for %s are not usable: %s", day.DateString(), day.Detail)
	}
	in.primary = day.PrimarySource
	bars, err := prices.UsableBars(ctx, q, date)
	if err != nil {
		return nil, err
	}
	for _, b := range bars {
		if !day.Excluded(b.Symbol) {
			in.closes[b.Symbol] = b.Close
		}
	}

	if err := p.readBooks(ctx, in, clock.Stocks, d.Holdings, d.Cash); err != nil {
		return nil, err
	}
	return in, nil
}

// readBooks reads the holdings, cash, books, paused strategies and the
// closes of the day before in.date in market, whose days the strategies
// trade on.
func (p *Proposer) readBooks(ctx context.Context, in *inputs, market clock.Market, held holdings.Set, cash *holdings.Cash) error {
	q := p.cfg.Store.Reader()
	if cash != nil {
		in.cash = cash.Amount
	}
	var set *holdings.Set
	if held.ID != 0 {
		set = &held
	}
	paused, err := books.Paused(ctx, q)
	if err != nil {
		return err
	}
	in.paused = books.Reasons(paused)
	if in.books, err = holdings.BooksOf(ctx, q, set, cash); err != nil {
		return err
	}
	for _, h := range held.Holdings {
		in.held[h.Symbol] = h.Quantity
	}
	// Each strategy's daily loss is measured from the closes of the
	// day before the signal's date.
	before, err := p.cfg.Calendar.DayBefore(market, in.date)
	if err != nil {
		return fmt.Errorf("proposal: %w", err)
	}
	if in.prior, err = prices.LatestCloses(ctx, q, before); err != nil {
		return err
	}
	in.bought, err = orders.CoinsBought(ctx, q, before)
	return err
}

// scheduled reports whether the strategy named runs on its own schedule.
func (p *Proposer) scheduled(name string) bool {
	for _, def := range p.cfg.Strategy.Strategies {
		if def.Name == name {
			return def.Scheduled()
		}
	}
	return false
}

// plan works out one signal's order. A non-empty why says why the signal
// makes no order.
func (p *Proposer) plan(ctx context.Context, s signals.Signal, in *inputs, session time.Time) (plan, string, error) {
	def, ok := p.defs[s.Strategy]
	if !ok {
		return plan{}, "its strategy is no longer in the strategy file", nil
	}
	pl := plan{
		order: orders.New{Strategy: s.Strategy, Symbol: s.Symbol, Date: session, Kind: s.Kind,
			Reason: s.Reason, StrategyHash: s.StrategyHash},
		risk: risk.Order{Strategy: s.Strategy, Symbol: s.Symbol, Session: session},
	}
	if in.run != nil {
		run, send := in.run.at, in.run.sendAt
		pl.order.Run, pl.order.SendAt, pl.risk.SendAt = &run, &send, &send
	}
	// A strategy sells only its own shares.
	own, _ := in.books.Find(s.Strategy, s.Symbol)
	held := own.Quantity

	if def.set.Blend != nil {
		// The rule asks again every day, so an order the broker may have
		// filled since the book was read would be made twice.
		open, err := p.unsettled(ctx, s, in.date)
		if err != nil {
			return plan{}, "", err
		}
		if open {
			return plan{}, "an earlier order for it has no final result yet; the next after-close run looks again", nil
		}
	}

	switch s.Kind {
	case signals.KindStopSell:
		if coins.IsSymbol(s.Symbol) {
			return p.coinProtect(s, in, pl, held)
		}
		stop := in.stops[stopKey(s.Strategy, s.Symbol)]
		if stop == nil {
			// A stop rule only sells at a stop it set, so this is a bug.
			return plan{}, "", fmt.Errorf("proposal: %s's protective sell for %s on %s has no stop recorded",
				s.Strategy, s.Symbol, in.date.Format(clock.DateLayout))
		}
		if held.IsZero() {
			return plan{}, "the stock is not held", nil
		}
		price := *stop
		pl.order.Quantity, pl.order.Price = held, &price
		pl.risk.Kind, pl.risk.Quantity, pl.risk.Price = risk.ProtectiveSell, held, price
		pl.order.Reason = fmt.Sprintf("%s; stop %s for all %s shares", s.Reason, price, held)
		return pl, "", nil

	case signals.KindSell, signals.KindTrim:
		if held.IsZero() {
			return plan{}, "the stock is not held", nil
		}
		q := held
		switch {
		case s.Kind == signals.KindTrim && def.set.Blend != nil:
			closePrice, ok := in.closes[s.Symbol]
			if !ok {
				return plan{}, "the stock has no checked close on the signal's date", nil
			}
			size, why, err := p.blend(ctx, *def.set.Blend, s, in, closePrice)
			if err != nil || why != "" {
				return plan{}, why, err
			}
			if q = size.Quantity; q.Cmp(held) > 0 {
				q = held
			}
			pl.order.Reason = fmt.Sprintf("%s; %s", s.Reason, size.Reason)
		case s.Kind == signals.KindTrim:
			half, err := p.policyFor(s.Symbol).Round(held.Decimal().Div(decimal.NewFromInt(2)))
			if err != nil {
				return plan{}, "", err
			}
			if half.IsZero() {
				return plan{}, fmt.Sprintf("half of %s shares rounds down to none", held), nil
			}
			q = half
			pl.order.Reason = fmt.Sprintf("%s; sells half the holding, %s of %s shares", s.Reason, q, held)
		default:
			pl.order.Reason = fmt.Sprintf("%s; sells all %s shares", s.Reason, q)
		}
		pl.order.Quantity = q
		pl.risk.Kind, pl.risk.Quantity = risk.Sell, q
		if in.run != nil {
			// Outside the regular session the broker takes limit orders
			// only, so a sell made at a run is a limit sell, priced below
			// the run's checked price by the buy limit margin.
			runPrice, ok := in.closes[s.Symbol]
			if !ok {
				return plan{}, "the stock has no checked price at the run", nil
			}
			limit, err := money.RoundPrice(runPrice.Decimal().Mul(decimal.NewFromInt(1).Sub(p.margin)))
			if err != nil {
				return plan{}, "", err
			}
			pl.order.Price, pl.risk.Price = &limit, limit
			pl.order.Reason += fmt.Sprintf("; limit %s is the run price of %s less %s", limit, runPrice, percent(p.margin))
		}
		return pl, "", nil
	}

	// A buy or an add.
	if def.set.Sizing == nil && def.set.Blend == nil {
		return plan{}, "the strategy has no sizing rule", nil
	}
	closePrice, ok := in.closes[s.Symbol]
	if !ok {
		if in.run != nil {
			return plan{}, "the stock has no checked price at the run", nil
		}
		return plan{}, "the stock has no checked close on the signal's date", nil
	}
	limit, err := money.RoundPrice(closePrice.Decimal().Mul(decimal.NewFromInt(1).Add(p.margin)))
	if err != nil {
		return plan{}, "", err
	}
	if def.set.Blend != nil {
		size, why, err := p.blend(ctx, *def.set.Blend, s, in, limit)
		if err != nil || why != "" {
			return plan{}, why, err
		}
		pl.order.Quantity, pl.order.Price = size.Quantity, &limit
		pl.order.Reason = fmt.Sprintf("%s; %s; limit %s is the close of %s plus %s", s.Reason, size.Reason, limit,
			closePrice, percent(p.margin))
		pl.risk.Kind, pl.risk.Quantity, pl.risk.Price = risk.Buy, size.Quantity, limit
		return pl, "", nil
	}
	bars, err := p.bars(ctx, s.Symbol, in, closePrice)
	if err != nil {
		return plan{}, "", err
	}
	stop, err := def.set.InitialStop(rules.Input{Symbol: s.Symbol, Bars: bars}, limit)
	if err != nil {
		return plan{}, "", err
	}
	capital, unvalued := in.bookValue(s.Strategy)
	size, err := def.set.Sizing.Size(rules.SizeInput{Symbol: s.Symbol, Price: limit, Stop: stop,
		Capital: capital, Policy: p.policyFor(s.Symbol)})
	if err != nil {
		if errors.Is(err, rules.ErrNoStop) {
			return plan{}, "its stop rules give no initial stop, which its sizing rule needs", nil
		}
		return plan{}, "", err
	}
	if size.Quantity.IsZero() {
		why := "the sizing rule buys no shares"
		if size.Reason != "" {
			why += ": " + size.Reason
		}
		if unvalued != "" {
			why += " (" + unvalued + ")"
		} else if !capital.IsPositive() {
			why += " (" + s.Strategy + "'s book has no value yet: it has not been given its capital)"
		}
		return plan{}, why, nil
	}
	of := "the close"
	if in.run != nil {
		of = "the run price"
	}
	reason := fmt.Sprintf("%s; %s; limit %s is %s of %s plus %s", s.Reason, size.Reason, limit, of, closePrice,
		percent(p.margin))
	if stop != nil {
		reason += fmt.Sprintf("; initial stop %s", *stop)
	}
	pl.order.Quantity, pl.order.Price, pl.order.Reason = size.Quantity, &limit, reason
	pl.risk.Kind, pl.risk.Quantity, pl.risk.Price = risk.Buy, size.Quantity, limit
	return pl, "", nil
}

// unsettled reports whether the signal's strategy has an order for its stock,
// for the signal's date or before, that was sent and has no final result.
func (p *Proposer) unsettled(ctx context.Context, s signals.Signal, date time.Time) (bool, error) {
	list, err := orders.InState(ctx, p.cfg.Store.Reader(), orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Unknown)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(o orders.Order) bool {
		return o.Strategy == s.Strategy && o.Symbol == s.Symbol && !clock.DateOf(o.Date).After(date)
	}), nil
}

// bars are the bars a signal's rules read: the stock's stored ones through
// the date, or through the day before and then the run's price at a run.
func (p *Proposer) bars(ctx context.Context, symbol string, in *inputs, runPrice money.Price) ([]rules.Bar, error) {
	from := in.date.AddDate(0, 0, -signals.DefaultHistoryDays)
	through := in.date
	if in.run != nil {
		// A run's bars are the days before its date and its own price.
		through = in.date.AddDate(0, 0, -1)
	}
	stored, err := prices.History(ctx, p.cfg.Store.Reader(), in.primary, symbol, from, through)
	if err != nil {
		return nil, err
	}
	bars := make([]rules.Bar, 0, len(stored)+1)
	for _, b := range stored {
		bars = append(bars, rules.Bar{Date: b.Date, High: b.High, Low: b.Low, Close: b.Close})
	}
	if in.run != nil {
		bars = append(bars, rules.Bar{Date: in.date, High: runPrice, Low: runPrice, Close: runPrice})
	}
	return bars, nil
}

// blend sizes a trend_blend signal: the shares that take the holding to the
// rule's target, worked out again from the closes and the book the signal was
// made from. why says why it makes no order.
func (p *Proposer) blend(ctx context.Context, r rules.TrendBlend, s signals.Signal, in *inputs,
	price money.Price) (size rules.Size, why string, err error) {
	capital, unvalued := in.bookValue(s.Strategy)
	if unvalued != "" {
		return rules.Size{}, unvalued, nil
	}
	bars, err := p.bars(ctx, s.Symbol, in, price)
	if err != nil {
		return rules.Size{}, "", err
	}
	ri := rules.Input{Symbol: s.Symbol, Bars: bars, Capital: capital}
	if h, ok := in.books.Find(s.Strategy, s.Symbol); ok {
		ri.Holding = &rules.Holding{Quantity: h.Quantity, Opened: h.Opened}
	}
	d, err := r.Decide(ri)
	if err != nil {
		return rules.Size{}, "", err
	}
	if !strings.HasSuffix(s.Reason, d.Reason) || (d.Outcome == rules.Trim) != (s.Kind == signals.KindTrim) {
		return rules.Size{}, "its book or prices have changed since the signal, which now reads: " + d.Reason, nil
	}
	if size, err = r.Order(ri, price, p.policyFor(s.Symbol)); err != nil {
		return rules.Size{}, "", err
	}
	if size.Quantity.IsZero() {
		return rules.Size{}, "the gap to its target is under one share: " + size.Reason, nil
	}
	return size, "", nil
}

// percent writes a fraction as a percentage, such as 0.005 as "0.5%".
func percent(f decimal.Decimal) string {
	return f.Mul(decimal.NewFromInt(100)).String() + "%"
}

// snapshot is the risk check's view at proposal: a preview for the order's
// session, from the holdings, cash and closes the rules ran with.
func (p *Proposer) snapshot(now time.Time, in *inputs, lim config.Limits, own map[string]config.StrategyLimits, watched []string, sw halt.State, healthy bool,
	day []risk.DayOrder) risk.Snapshot {
	bookHeld, bookCash := in.books.Positions()
	return risk.Snapshot{
		Now:       now,
		Calendar:  p.cfg.Calendar,
		Preview:   true,
		Limits:    lim,
		Sectors:   p.cfg.Strategy.Sectors,
		Watchlist: watched,
		Held:      in.held,
		Cash:      in.cash,
		Books:     risk.NewBooks(p.cfg.Strategy, own, bookHeld, bookCash, in.bought, in.paused),
		// The session's previous close is the signal's date's close.
		LastCloses:    in.closes,
		PriorCloses:   in.prior,
		DayOrders:     day,
		SwitchOff:     !sw.On(),
		BrokerHealthy: healthy,
	}
}

// dayOrders is the session's other orders that count against its limits, as
// the risk check's DayOrder describes them: approved, sent, filled or
// unknown, leaving out the order being checked. Orders waiting for approval
// do not count until they are approved, so you choose among them, and the
// check before sending sees every order approved by then. A protective stop
// counts only once it has filled.
func dayOrders(list []orders.Order, except int64, closes map[string]money.Price) []risk.DayOrder {
	var out []risk.DayOrder
	for _, o := range list {
		if o.ID == except {
			continue
		}
		switch o.State {
		case orders.Approved, orders.Submitted, orders.Accepted, orders.Unknown:
			if o.Protective() {
				continue
			}
		case orders.PartiallyFilled, orders.Filled:
		default:
			continue
		}
		d := risk.DayOrder{Strategy: o.Strategy, Symbol: o.Symbol, Kind: riskKind(o.Kind), Override: o.Overrides}
		switch {
		case o.Price != nil:
			d.Value = o.Price.Mul(o.Quantity)
		default:
			if c, ok := closes[o.Symbol]; ok {
				d.Value = c.Mul(o.Quantity)
			}
		}
		d.Open = d.Kind == risk.Buy && o.State != orders.Filled
		out = append(out, d)
	}
	return out
}

func riskKind(k signals.Kind) risk.Kind {
	switch k {
	case signals.KindBuy, signals.KindAdd:
		return risk.Buy
	case signals.KindStopSell:
		return risk.ProtectiveSell
	default:
		return risk.Sell
	}
}

// policyFor is the quantity rule for symbol: a coin's own increment, or the
// fractional-shares setting for a stock.
func (p *Proposer) policyFor(symbol string) money.QuantityPolicy {
	if coins.IsSymbol(symbol) {
		return coins.Policy(symbol, true)
	}
	return p.policy
}

// coinProtect plans a coin's protective sell. A coin has no resting stop at
// the broker, so the stop rules are checked at each run against the run's
// checked price; when the price is at or below the stop, the whole holding
// goes as a limit sell the buy limit margin below the run price, sent at
// this same run, without approval.
func (p *Proposer) coinProtect(s signals.Signal, in *inputs, pl plan, held money.Quantity) (plan, string, error) {
	if in.run == nil {
		return plan{}, "a coin is checked against its stop only at the strategy's runs", nil
	}
	if held.IsZero() {
		return plan{}, "the coin is not held", nil
	}
	runPrice, ok := in.closes[s.Symbol]
	if !ok {
		return plan{}, "the coin has no checked price at the run", nil
	}
	limit, err := coins.RoundPrice(s.Symbol, runPrice.Decimal().Mul(decimal.NewFromInt(1).Sub(p.margin)))
	if err != nil {
		return plan{}, "", err
	}
	// It is an order of the run's own day, even when the next run, which the
	// run's other orders are for, is on the day after.
	now := in.run.at
	pl.order.SendAt, pl.risk.SendAt = &now, &now
	pl.order.Date, pl.risk.Session = in.date, in.date
	pl.order.Quantity, pl.order.Price = held, &limit
	pl.risk.Kind, pl.risk.Quantity, pl.risk.Price = risk.ProtectiveSell, held, limit
	stop := ""
	if st := in.stops[stopKey(s.Strategy, s.Symbol)]; st != nil {
		stop = " at or below its stop of " + st.String()
	}
	pl.order.Reason = fmt.Sprintf("%s; the run price of %s is%s, so all %s sell at a limit of %s, the run price less %s, sent at once",
		s.Reason, runPrice, stop, held, limit, percent(p.margin))
	return pl, "", nil
}
