// Package dividends records a dividend paid into the account in cash: a new
// snapshot with the holdings unchanged and the cash raised by the payment,
// split between the books that held the shares (migration 0018).
//
// The books are paid by the shares each held as the record date began, read
// from the newest snapshot recorded before then. When those shares add up to
// the shares the payment was made on, each book gets its share of the
// payment, rounded down to the cent, and the cents left over go one at a time
// to the books holding the most shares. When they do not add up, or nothing
// was recorded before the record date, the whole payment goes to the
// unassigned book and the reason is kept: a strategy is never paid on shares
// its book cannot show.
//
// A payment is recorded once, by its broker id; recording it again does
// nothing.
package dividends

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// Payment is one dividend paid into the account in cash.
type Payment struct {
	// BrokerID is the broker's id for the payment, or paper:<symbol>:<date>
	// for one the paper broker paid.
	BrokerID string
	Symbol   string
	// Amount is the cash paid, in dollars to the cent.
	Amount money.Money
	// Shares is the shares the payment was made on.
	Shares money.Quantity
	// RecordDate is the record date, a calendar date. The books that held
	// the shares as it began, Eastern time, are paid.
	RecordDate time.Time
	// PaidAt is when the cash reached the account.
	PaidAt time.Time
	// Among, when set, limits the books the payment is split between to
	// those it accepts: in live mode the live broker's payment is split
	// between the books it holds for, and the paper broker's between the
	// paper_only books. The unassigned book is among the live broker's.
	Among func(strategy string) bool
}

// Part is one book's part of a payment.
type Part struct {
	Strategy string
	Shares   money.Quantity
	Amount   money.Money
}

// Recorded is what Record did with a payment.
type Recorded struct {
	// Done is false when the payment had been recorded before, and nothing
	// was written.
	Done  bool
	Parts []Part
	// UnassignedBecause says why the whole payment went to the unassigned
	// book, or is "" when it was split by the books' shares.
	UnassignedBecause string
	// Cash is the cash reading the payment made.
	Cash holdings.Cash
}

// ErrPayment is wrapped by the error Record returns for a payment it cannot
// record as given.
var ErrPayment = errors.New("dividends: bad payment")

// dateLayout is a record date's form.
const dateLayout = "2006-01-02"

// Record records p, unless it was recorded before, as a new snapshot made
// at at, which must not be before the newest snapshot. It runs inside the
// caller's transaction on the store's writer.
func Record(ctx context.Context, tx holdings.Execer, p Payment, at time.Time) (Recorded, error) {
	if err := check(p); err != nil {
		return Recorded{}, err
	}
	var seen int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM dividend_payments WHERE broker_id = ?`, p.BrokerID).Scan(&seen); err != nil {
		return Recorded{}, fmt.Errorf("dividends: %w", err)
	}
	if seen > 0 {
		return Recorded{}, nil
	}
	parts, because, err := split(ctx, tx, p)
	if err != nil {
		return Recorded{}, err
	}
	bk, err := holdings.ReadBook(ctx, tx)
	if err != nil {
		return Recorded{}, fmt.Errorf("dividends: %w", err)
	}
	for _, pt := range parts {
		bk.Credit(pt.Strategy, pt.Amount)
	}
	_, cash, err := bk.Write(ctx, tx, holdings.SourceDividend, at)
	if err != nil {
		return Recorded{}, fmt.Errorf("dividends: %w", err)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO dividend_payments (broker_id, symbol, amount, shares, record_date, paid_at, cash_id, unassigned_because)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.BrokerID, p.Symbol, p.Amount.String(), p.Shares.String(), dateText(p.RecordDate), store.FormatTime(p.PaidAt),
		cash.ID, because)
	if err != nil {
		return Recorded{}, fmt.Errorf("dividends: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Recorded{}, fmt.Errorf("dividends: %w", err)
	}
	for _, pt := range parts {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dividend_shares (payment_id, strategy, shares, amount) VALUES (?, ?, ?, ?)`,
			id, pt.Strategy, pt.Shares.String(), pt.Amount.String()); err != nil {
			return Recorded{}, fmt.Errorf("dividends: %w", err)
		}
	}
	return Recorded{Done: true, Parts: parts, UnassignedBecause: because, Cash: cash}, nil
}

func check(p Payment) error {
	switch {
	case p.BrokerID == "" || len(p.BrokerID) > 200:
		return fmt.Errorf("%w: its id %q", ErrPayment, p.BrokerID)
	case !p.Amount.IsPositive() || !p.Amount.IsCents():
		return fmt.Errorf("%w: %s's amount %s is not a positive amount in cents", ErrPayment, p.Symbol, p.Amount)
	case p.Shares.Decimal().IsNegative():
		return fmt.Errorf("%w: %s's shares %s", ErrPayment, p.Symbol, p.Shares)
	case p.RecordDate.IsZero() || p.PaidAt.IsZero():
		return fmt.Errorf("%w: %s's record date or payment time is missing", ErrPayment, p.Symbol)
	}
	if err := prices.CheckSymbol(p.Symbol); err != nil {
		return fmt.Errorf("%w: %w", ErrPayment, err)
	}
	return nil
}

// dateText writes a calendar date by its own year, month and day.
func dateText(t time.Time) string { return t.UTC().Format(dateLayout) }

// recordStart is when the record date began, Eastern time.
func recordStart(d time.Time) time.Time {
	y, m, day := d.UTC().Date()
	return time.Date(y, m, day, 0, 0, 0, 0, clock.Eastern)
}

// split divides p between the books by the shares each held as the record
// date began, or gives it all to the unassigned book with the reason.
func split(ctx context.Context, q holdings.Querier, p Payment) ([]Part, string, error) {
	all := func(because string) ([]Part, string, error) {
		return []Part{{Strategy: holdings.Unassigned, Shares: p.Shares, Amount: p.Amount}}, because, nil
	}
	start := recordStart(p.RecordDate)
	set, err := holdings.AsOf(ctx, q, start)
	if errors.Is(err, holdings.ErrNone) {
		return all("no holdings were recorded before its record date, " + dateText(p.RecordDate))
	}
	if err != nil {
		return nil, "", fmt.Errorf("dividends: %w", err)
	}
	cash, err := holdings.CashAsOf(ctx, q, start)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, "", fmt.Errorf("dividends: %w", err)
	}
	var cp *holdings.Cash
	if err == nil {
		cp = &cash
	}
	books, err := holdings.BooksOf(ctx, q, &set, cp)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("dividends: %w", err)
	}
	var parts []Part
	var held money.Quantity
	for _, name := range books.Names() {
		if p.Among != nil && !p.Among(name) {
			continue
		}
		if h, ok := books.Find(name, p.Symbol); ok {
			parts = append(parts, Part{Strategy: name, Shares: h.Quantity})
			held = held.Add(h.Quantity)
		}
	}
	if !held.Equal(p.Shares) || held.IsZero() {
		return all(fmt.Sprintf("the books held %s shares of %s as its record date, %s, began, and it was paid on %s",
			held, p.Symbol, dateText(p.RecordDate), p.Shares))
	}
	// Each book's share rounded down to the cent, then the cents left over
	// one at a time to the books holding the most shares.
	cents := p.Amount.Decimal().Shift(2)
	given := decimal.Zero
	for i := range parts {
		c := cents.Mul(parts[i].Shares.Decimal()).Div(held.Decimal()).Floor()
		parts[i].Amount = money.FromDecimal(c.Shift(-2))
		given = given.Add(c)
	}
	order := make([]int, len(parts))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return parts[b].Shares.Cmp(parts[a].Shares) })
	for k := 0; given.LessThan(cents); k++ {
		i := order[k%len(order)]
		parts[i].Amount = parts[i].Amount.Add(money.FromDecimal(decimal.New(1, -2)))
		given = given.Add(decimal.NewFromInt(1))
	}
	slices.SortFunc(parts, func(a, b Part) int { return cmp.Compare(a.Strategy, b.Strategy) })
	return parts, "", nil
}
