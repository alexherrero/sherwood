package rebalance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// How many days a rebalance has to move its money, and then to top up the
// strategies that buy and hold. The amounts are fixed when it starts, so one
// left unfinished would go on trading on old figures.
const (
	SellDays  = 14
	TopUpDays = 7
)

// The ways a rebalance ends.
const (
	Finished = "finished"
	Stopped  = "you stopped it"
)

// Book is one strategy's part of a rebalance under way.
type Book struct {
	Strategy string
	// Amount is the dollars to move into the book, below zero for out of it,
	// and Moved how much of it has moved.
	Amount, Moved money.Money
	// Sells are the shares still to sell, for a book that has more to give.
	Sells []Remaining
	// TopUp is the money a strategy that buys and holds has taken and not
	// yet spent on a top-up; zero until all the money has moved. Ordered is
	// how much of it top-ups already made may still spend. ToppedUp lists the
	// stocks it has bought more of.
	TopUp    money.Money
	Ordered  money.Money
	ToppedUp []string
}

// Left is what has still to move, out of or into the book, above zero.
func (b Book) Left() money.Money { return b.Amount.Sub(b.Moved).Abs() }

// Remaining is shares of a stock still to sell.
type Remaining struct {
	Symbol string
	Shares money.Quantity
}

// Status is a rebalance as it stands.
type Status struct {
	ID      int64
	Mode    config.Mode
	Started time.Time
	// MovedAt is when the last of the money had moved; zero until then.
	MovedAt time.Time
	// Outcome says why it ended, or is "" while it is under way.
	Outcome string
	Books   []Book
	// Moves are the cash moves Start or Continue has just made.
	Moves []books.Shift
}

// Open reports whether the rebalance is still under way.
func (s Status) Open() bool { return s.Outcome == "" }

// Totals are the dollars to move between the strategies in all, and the
// dollars moved so far.
func (s Status) Totals() (amount, moved money.Money) {
	for _, b := range s.Books {
		if b.Amount.IsPositive() {
			amount, moved = amount.Add(b.Amount), moved.Add(b.Moved)
		}
	}
	return amount, moved
}

// Start begins the rebalance want, which Make must still give (ErrChanged
// otherwise), and moves the free cash at once. Only one may be under way
// (ErrOpen). It makes no order: the evening run does.
func Start(ctx context.Context, s *store.Store, file *config.Strategy, want Plan, at time.Time) (Status, error) {
	var st Status
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		if _, err := Current(ctx, tx); !errors.Is(err, ErrNone) {
			if err != nil {
				return err
			}
			return ErrOpen
		}
		now, err := Make(ctx, tx, file, want.Mode, at)
		if err != nil {
			return err
		}
		if !now.equal(want) || !now.Needed() {
			return ErrChanged
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO rebalances (mode, started_at) VALUES (?, ?)`, string(now.Mode), store.FormatTime(at))
		if err != nil {
			return fmt.Errorf("rebalance: starting: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("rebalance: starting: %w", err)
		}
		for _, l := range now.Lines {
			if l.Amount.IsZero() {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO rebalance_books (rebalance_id, strategy, amount, moved) VALUES (?, ?, ?, '0.00')`,
				id, l.Strategy, l.Amount); err != nil {
				return fmt.Errorf("rebalance: recording %s's part: %w", l.Strategy, err)
			}
			for _, sell := range l.Sells {
				if _, err := tx.ExecContext(ctx, `INSERT INTO rebalance_sells (rebalance_id, strategy, symbol, shares) VALUES (?, ?, ?, ?)`,
					id, l.Strategy, sell.Symbol, sell.Shares); err != nil {
					return fmt.Errorf("rebalance: recording %s's sell of %s: %w", l.Strategy, sell.Symbol, err)
				}
			}
		}
		st, err = carryOn(ctx, tx, file, now.Mode, at)
		return err
	})
	return st, err
}

// Continue carries the rebalance under way on, at an evening run: it moves the
// cash the sells have brought in, and says what is still to sell or top up.
// It ends one whose time has run out, or that the trading mode or the strategy
// file no longer fits. It returns ErrNone when none is under way.
func Continue(ctx context.Context, s *store.Store, file *config.Strategy, mode config.Mode, at time.Time) (Status, error) {
	var st Status
	err := inTx(ctx, s, func(tx *sql.Tx) (err error) {
		st, err = carryOn(ctx, tx, file, mode, at)
		return err
	})
	return st, err
}

func carryOn(ctx context.Context, tx *sql.Tx, file *config.Strategy, mode config.Mode, at time.Time) (Status, error) {
	st, err := Current(ctx, tx)
	if err != nil {
		return Status{}, err
	}
	defs := byName(file)
	if why := st.misfit(defs, mode); why != "" {
		_, err := st.drop(ctx, tx, why, at)
		return st, err
	}
	own, err := holdings.CurrentBooks(ctx, tx)
	if err != nil {
		return st, fmt.Errorf("rebalance: %w", err)
	}
	open, err := openOrders(ctx, tx)
	if err != nil {
		return st, err
	}
	if st.MovedAt.IsZero() {
		if err := st.move(ctx, tx, own, open, at); err != nil {
			return st, err
		}
		closes, err := freshCloses(ctx, tx, at)
		if err != nil {
			return st, err
		}
		left := false
		for i := range st.Books {
			b := &st.Books[i]
			b.Sells = slices.DeleteFunc(b.Sells, func(r Remaining) bool {
				_, held := own.Find(b.Strategy, r.Symbol)
				c, priced := closes[r.Symbol]
				return !held || (priced && c.Mul(r.Shares).Cmp(Smallest) < 0)
			})
			if b.Amount.IsPositive() || b.Left().Cmp(Smallest) < 0 {
				b.Sells = nil
			}
			left = left || len(b.Sells) > 0
		}
		if left && at.Before(st.Started.AddDate(0, 0, SellDays)) {
			return st, nil
		}
		if err := st.sold(ctx, tx, at); err != nil {
			return st, err
		}
	}
	topUps, err := st.topUps(ctx, tx, defs)
	switch {
	case err != nil:
		return st, err
	case !topUps:
		return st, st.end(ctx, tx, st.finish(), at)
	case !at.Before(st.MovedAt.AddDate(0, 0, TopUpDays)):
		return st, st.end(ctx, tx, fmt.Sprintf("%d days passed before every strategy had topped up what it holds", TopUpDays), at)
	}
	return st, nil
}

func byName(file *config.Strategy) map[string]config.StrategyDef {
	defs := map[string]config.StrategyDef{}
	for _, def := range file.Strategies {
		defs[def.Name] = def
	}
	return defs
}

// misfit says why the rebalance no longer fits the strategy file or the
// trading mode, or is "".
func (s Status) misfit(defs map[string]config.StrategyDef, mode config.Mode) string {
	if s.Mode != mode {
		return fmt.Sprintf("the trading mode changed from %s to %s", s.Mode, mode)
	}
	for _, b := range s.Books {
		def, ok := defs[b.Strategy]
		if !ok {
			return b.Strategy + " is no longer in the strategy file"
		}
		if mode == config.ModeLive && def.PaperOnly {
			return b.Strategy + " now trades on paper only"
		}
	}
	return ""
}

// Fit ends the rebalance under way when it no longer fits the strategy file
// or the trading mode, and declines its orders that have not been sent. It is
// for when sherwood starts, which is when either can have changed: an order
// made for a rebalance on paper must not go out with real money the next
// morning. It returns what ended it, or "".
func Fit(ctx context.Context, s *store.Store, file *config.Strategy, mode config.Mode, at time.Time) (string, error) {
	var why string
	err := inTx(ctx, s, func(tx *sql.Tx) error {
		st, err := Current(ctx, tx)
		if errors.Is(err, ErrNone) {
			return nil
		}
		if err != nil {
			return err
		}
		if why = st.misfit(byName(file), mode); why == "" {
			return nil
		}
		_, err = st.drop(ctx, tx, why, at)
		return err
	})
	return why, err
}

// sold records that the selling is over, so what the strategies took may be
// spent.
func (s *Status) sold(ctx context.Context, tx *sql.Tx, at time.Time) error {
	for i := range s.Books {
		s.Books[i].Sells = nil
	}
	s.MovedAt = at
	if _, err := tx.ExecContext(ctx, `UPDATE rebalances SET moved_at = ? WHERE id = ?`, store.FormatTime(at), s.ID); err != nil {
		return fmt.Errorf("rebalance: recording that the money has moved: %w", err)
	}
	return nil
}

// topUps works out each book's money to top up with, and reports whether any
// has some.
func (s *Status) topUps(ctx context.Context, q Querier, defs map[string]config.StrategyDef) (bool, error) {
	some := false
	for i := range s.Books {
		b := &s.Books[i]
		var err error
		if b.TopUp, err = s.toSpend(ctx, q, *b, defs[b.Strategy]); err != nil {
			return false, err
		}
		some = some || b.TopUp.Cmp(Smallest) >= 0
	}
	return some, nil
}

// finish words an end that leaves nothing to do.
func (s Status) finish() string {
	if amount, moved := s.Totals(); amount.Sub(moved).Cmp(Smallest) >= 0 {
		return fmt.Sprintf("it moved %s of the %s planned; the rest could not be sold within the strategies' limits, or in %d days", moved, amount, SellDays)
	}
	return Finished
}

// move gives the free cash of the books with more to give to those with more
// to take, in proportion to what each has still to take.
func (s *Status) move(ctx context.Context, tx *sql.Tx, own holdings.Books, open openWork, at time.Time) error {
	shifts := make([]books.Shift, len(s.Books))
	var pot, want money.Money
	for i, b := range s.Books {
		shifts[i].Strategy = b.Strategy
		if b.Amount.IsPositive() {
			want = want.Add(b.Left())
			continue
		}
		free := atLeastZero(floorCents(own.CashOf(b.Strategy).Sub(open.buys[b.Strategy])))
		give := least(free, b.Left())
		shifts[i].Amount, pot = give.Neg(), pot.Add(give)
	}
	if !pot.IsPositive() {
		return nil
	}
	left := pot
	for i, b := range s.Books {
		if !b.Amount.IsPositive() {
			continue
		}
		part := floorCents(money.FromDecimal(b.Left().Decimal().Mul(pot.Decimal()).Div(want.Decimal())))
		shifts[i].Amount, left = part, left.Sub(part)
	}
	for i, b := range s.Books { // the odd cents
		if b.Amount.IsPositive() && left.IsPositive() {
			more := least(left, b.Left().Sub(shifts[i].Amount))
			shifts[i].Amount, left = shifts[i].Amount.Add(more), left.Sub(more)
		}
	}
	if err := books.Transfer(ctx, tx, shifts, at); err != nil {
		return err
	}
	for i, sh := range shifts {
		if sh.Amount.IsZero() {
			continue
		}
		b := &s.Books[i]
		b.Moved = b.Moved.Add(sh.Amount)
		if _, err := tx.ExecContext(ctx, `UPDATE rebalance_books SET moved = ? WHERE rebalance_id = ? AND strategy = ?`,
			b.Moved, s.ID, b.Strategy); err != nil {
			return fmt.Errorf("rebalance: recording %s's move: %w", b.Strategy, err)
		}
		s.Moves = append(s.Moves, sh)
	}
	return nil
}

// toSpend is the money b took and has not spent on top-ups, when its strategy
// buys and holds. Any other strategy's rules use the cash themselves.
func (s Status) toSpend(ctx context.Context, q Querier, b Book, def config.StrategyDef) (money.Money, error) {
	if !b.Moved.IsPositive() || def.Scheduled() ||
		!slices.ContainsFunc(def.Rules, func(r config.Rule) bool { return r.Type == config.RuleBuyAndHold }) {
		return money.Money{}, nil
	}
	left := b.Moved
	list, err := s.orders(ctx, q)
	if err != nil {
		return left, err
	}
	for _, o := range list {
		if o.Strategy != b.Strategy || o.Side != signals.SideBuy {
			continue
		}
		fills, err := orders.Fills(ctx, q, o.ID)
		if err != nil {
			return left, err
		}
		for _, f := range fills {
			left = left.Sub(f.Value)
		}
	}
	return atLeastZero(left), nil
}

// Finish says that the step the rebalance id is at has no more to do. Done
// selling, such as when less than one whole share is left to sell, it goes on
// to the top-ups at the next evening run, or ends when there are none. Done
// topping up, it ends. It returns ErrNone when id has already ended.
func Finish(ctx context.Context, s *store.Store, file *config.Strategy, id int64, at time.Time) (Status, error) {
	var st Status
	err := inTx(ctx, s, func(tx *sql.Tx) (err error) {
		if st, err = Current(ctx, tx); err != nil {
			return err
		}
		if st.ID != id {
			return ErrNone
		}
		if st.MovedAt.IsZero() {
			if err := st.sold(ctx, tx, at); err != nil {
				return err
			}
			if more, err := st.topUps(ctx, tx, byName(file)); err != nil || more {
				return err
			}
		}
		return st.end(ctx, tx, st.finish(), at)
	})
	return st, err
}

// Stop ends the rebalance under way. Money already moved stays where it is,
// and its orders that have not been sent are declined.
func Stop(ctx context.Context, s *store.Store, at time.Time) (Status, int, error) {
	var st Status
	declined := 0
	err := inTx(ctx, s, func(tx *sql.Tx) (err error) {
		if st, err = Current(ctx, tx); err != nil {
			return err
		}
		declined, err = st.drop(ctx, tx, Stopped, at)
		return err
	})
	return st, declined, err
}

// drop ends the rebalance before its time and declines its orders that have
// not been sent, counting them. It declines them as the proposer that made
// them, not as you, because a decline of yours can be taken back.
func (s *Status) drop(ctx context.Context, tx *sql.Tx, why string, at time.Time) (int, error) {
	list, err := s.orders(ctx, tx)
	if err != nil {
		return 0, err
	}
	declined := 0
	for _, o := range list {
		if o.State != orders.AwaitingApproval && o.State != orders.Approved {
			continue
		}
		if _, err := orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Declined, Actor: orders.Proposer,
			Reason: "The rebalance it was for ended: " + why + ".", At: at}); err != nil {
			return 0, err
		}
		declined++
	}
	return declined, s.end(ctx, tx, why, at)
}

func (s *Status) end(ctx context.Context, tx *sql.Tx, outcome string, at time.Time) error {
	s.Outcome = outcome
	if _, err := tx.ExecContext(ctx, `UPDATE rebalances SET ended_at = ?, outcome = ? WHERE id = ?`,
		store.FormatTime(at), outcome, s.ID); err != nil {
		return fmt.Errorf("rebalance: ending: %w", err)
	}
	return nil
}

// Running reports whether the rebalance id is still under way.
func Running(ctx context.Context, q Querier, id int64) (bool, error) {
	var on bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rebalances WHERE id = ? AND ended_at IS NULL)`, id).Scan(&on); err != nil {
		return false, fmt.Errorf("rebalance: reading whether it is under way: %w", err)
	}
	return on, nil
}

// Current reads the rebalance under way, or ErrNone.
func Current(ctx context.Context, q Querier) (Status, error) {
	var s Status
	var mode, started string
	var movedAt sql.NullString
	err := q.QueryRowContext(ctx, `SELECT id, mode, started_at, moved_at FROM rebalances WHERE ended_at IS NULL`).
		Scan(&s.ID, &mode, &started, &movedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Status{}, ErrNone
	}
	if err != nil {
		return Status{}, fmt.Errorf("rebalance: reading the one under way: %w", err)
	}
	s.Mode = config.Mode(mode)
	if s.Started, err = store.ParseTime(started); err != nil {
		return Status{}, fmt.Errorf("rebalance: %w", err)
	}
	if movedAt.Valid {
		if s.MovedAt, err = store.ParseTime(movedAt.String); err != nil {
			return Status{}, fmt.Errorf("rebalance: %w", err)
		}
	}
	if err := s.readBooks(ctx, q); err != nil {
		return Status{}, err
	}
	return s, s.readSells(ctx, q)
}

func (s *Status) readBooks(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx, `SELECT strategy, amount, moved FROM rebalance_books WHERE rebalance_id = ? ORDER BY strategy`, s.ID)
	if err != nil {
		return fmt.Errorf("rebalance: reading its books: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var b Book
		if err := rows.Scan(&b.Strategy, &b.Amount, &b.Moved); err != nil {
			return fmt.Errorf("rebalance: reading its books: %w", err)
		}
		s.Books = append(s.Books, b)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("rebalance: reading its books: %w", err)
	}
	return nil
}

// readSells fills in each book's shares still to sell, the stocks topped up
// and what open top-ups may spend, from the planned sells and what the rebalance's orders have filled.
func (s *Status) readSells(ctx context.Context, q Querier) error {
	list, err := s.orders(ctx, q)
	if err != nil {
		return err
	}
	sold := map[bookStock]money.Quantity{}
	for _, o := range list {
		fills, err := orders.Fills(ctx, q, o.ID)
		if err != nil {
			return err
		}
		k := bookStock{o.Strategy, o.Symbol}
		for _, f := range fills {
			if o.Side == signals.SideSell {
				sold[k] = sold[k].Add(f.Quantity)
			}
		}
		if o.Side != signals.SideBuy {
			continue
		}
		i := slices.IndexFunc(s.Books, func(b Book) bool { return b.Strategy == o.Strategy })
		if i < 0 {
			continue
		}
		b := &s.Books[i]
		if len(fills) > 0 && !slices.Contains(b.ToppedUp, o.Symbol) {
			b.ToppedUp = append(b.ToppedUp, o.Symbol)
		}
		if slices.Contains(unsettled, o.State) && o.Price != nil {
			left, err := unfilled(ctx, q, o)
			if err != nil {
				return err
			}
			b.Ordered = b.Ordered.Add(o.Price.Mul(left))
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT strategy, symbol, shares FROM rebalance_sells WHERE rebalance_id = ? ORDER BY strategy, symbol`, s.ID)
	if err != nil {
		return fmt.Errorf("rebalance: reading its sells: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k bookStock
		var shares money.Quantity
		if err := rows.Scan(&k.strategy, &k.symbol, &shares); err != nil {
			return fmt.Errorf("rebalance: reading its sells: %w", err)
		}
		left, err := shares.Sub(sold[k])
		if err != nil || left.IsZero() {
			continue
		}
		for i := range s.Books {
			if s.Books[i].Strategy == k.strategy {
				s.Books[i].Sells = append(s.Books[i].Sells, Remaining{Symbol: k.symbol, Shares: left})
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("rebalance: reading its sells: %w", err)
	}
	return nil
}

// orders lists the rebalance's orders, oldest first.
func (s Status) orders(ctx context.Context, q Querier) ([]orders.Order, error) {
	rows, err := q.QueryContext(ctx, `SELECT order_id FROM rebalance_orders WHERE rebalance_id = ? ORDER BY order_id`, s.ID)
	if err != nil {
		return nil, fmt.Errorf("rebalance: reading its orders: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("rebalance: reading its orders: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rebalance: reading its orders: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("rebalance: reading its orders: %w", err)
	}
	out := make([]orders.Order, 0, len(ids))
	for _, id := range ids {
		o, err := orders.Get(ctx, q, id)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// Ordered reports whether the order was made for a rebalance.
func Ordered(ctx context.Context, q Querier, orderID int64) (bool, error) {
	var is bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rebalance_orders WHERE order_id = ?)`, orderID).Scan(&is); err != nil {
		return false, fmt.Errorf("rebalance: reading whether order %d is for one: %w", orderID, err)
	}
	return is, nil
}

// Link records that an order just made is for the rebalance id.
func Link(ctx context.Context, tx *sql.Tx, id, orderID int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO rebalance_orders (order_id, rebalance_id) VALUES (?, ?)`, orderID, id); err != nil {
		return fmt.Errorf("rebalance: recording its order %d: %w", orderID, err)
	}
	return nil
}

func inTx(ctx context.Context, s *store.Store, f func(tx *sql.Tx) error) error {
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("rebalance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rebalance: committing: %w", err)
	}
	return nil
}
