package holdings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/store"
)

// Unassigned names the book of shares and cash that no strategy owns yet,
// such as holdings imported from the broker. The strategy file refuses a
// strategy of this name, so it can never be mistaken for one.
const Unassigned = config.UnassignedBook

// Errors a Book returns for a change it cannot apply.
var (
	// ErrNotHeld means a sell of a stock that is not held.
	ErrNotHeld = errors.New("holdings: a sell of a stock that is not held")
	// ErrOversold means a sell of more shares than are held.
	ErrOversold = errors.New("holdings: a sell of more shares than are held")
	// ErrBooksExceed means an account-wide reading holds fewer shares or
	// less cash than the strategies' books already own, so the books cannot
	// be carried over onto it without guessing which strategy lost them.
	ErrBooksExceed = errors.New("holdings: the strategies' books own more than the reading holds")
)

// costPlaces is how many places an average cost is kept to after an add.
const costPlaces = 6

// Books is the current holdings and cash, account-wide and split into one
// book per strategy (and the unassigned book). The books always add up to
// the account: every share of every holding and every dollar of cash belongs
// to exactly one book.
type Books struct {
	// Set is the account-wide holdings snapshot the books belong to.
	Set Set
	// HasSet is false when no holdings have ever been recorded.
	HasSet bool
	// Cash is the account-wide cash reading the books' cash belongs to.
	Cash Cash
	// HasCash is false when no cash has ever been recorded.
	HasCash bool

	held map[string]map[string]Holding
	cash map[string]money.Money
}

// CurrentBooks reads the newest holdings snapshot and cash reading and their
// books. With neither recorded it returns ErrNone. A snapshot or reading
// written with no books (before books existed, or by a low-level Replace)
// reads as wholly unassigned. Books that do not add up to their snapshot or
// reading are ErrCorrupt.
func CurrentBooks(ctx context.Context, q Querier) (Books, error) {
	b := Books{held: map[string]map[string]Holding{}, cash: map[string]money.Money{}}
	set, err := Current(ctx, q)
	switch {
	case errors.Is(err, ErrNone):
	case err != nil:
		return Books{}, err
	default:
		b.Set, b.HasSet = set, true
	}
	cash, err := LatestCash(ctx, q)
	switch {
	case errors.Is(err, ErrNone):
	case err != nil:
		return Books{}, err
	default:
		b.Cash, b.HasCash = cash, true
	}
	if !b.HasSet && !b.HasCash {
		return Books{}, ErrNone
	}
	return b.read(ctx, q)
}

// BooksOf reads the books of a given holdings snapshot and cash reading,
// such as the ones a rules run read as of its time (AsOf, CashAsOf). Either
// may be nil when none had been recorded by then.
func BooksOf(ctx context.Context, q Querier, set *Set, cash *Cash) (Books, error) {
	b := Books{held: map[string]map[string]Holding{}, cash: map[string]money.Money{}}
	if set != nil {
		b.Set, b.HasSet = *set, true
	}
	if cash != nil {
		b.Cash, b.HasCash = *cash, true
	}
	return b.read(ctx, q)
}

func (b Books) read(ctx context.Context, q Querier) (Books, error) {
	if b.HasSet {
		if err := b.readHoldings(ctx, q); err != nil {
			return Books{}, err
		}
	}
	if b.HasCash {
		if err := b.readCash(ctx, q); err != nil {
			return Books{}, err
		}
	}
	return b, nil
}

func (b *Books) readHoldings(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx,
		`SELECT strategy, symbol, quantity, average_cost, opened_on FROM book_holdings
		 WHERE snapshot_id = ? AND revision = (SELECT max(revision) FROM book_holdings WHERE snapshot_id = ?)
		 ORDER BY strategy, symbol`,
		b.Set.ID, b.Set.ID)
	if err != nil {
		return fmt.Errorf("holdings: reading the books of snapshot %d: %w", b.Set.ID, err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var (
			strategy, opened string
			h                Holding
		)
		if err := rows.Scan(&strategy, &h.Symbol, &h.Quantity, &h.AverageCost, &opened); err != nil {
			return fmt.Errorf("holdings: reading the books of snapshot %d: %w", b.Set.ID, err)
		}
		if h.Opened, err = time.ParseInLocation(store.DateLayout, opened, clock.Eastern); err != nil {
			return fmt.Errorf("holdings: snapshot %d, %s's %s: opened date %q: %w", b.Set.ID, strategy, h.Symbol, opened, err)
		}
		b.put(strategy, h)
		n++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("holdings: reading the books of snapshot %d: %w", b.Set.ID, err)
	}
	if n == 0 {
		for _, h := range b.Set.Holdings {
			b.put(Unassigned, h)
		}
		return nil
	}
	// Every share of the snapshot belongs to exactly one book.
	sums := map[string]money.Quantity{}
	for _, byStock := range b.held {
		for sym, h := range byStock {
			sums[sym] = sums[sym].Add(h.Quantity)
		}
	}
	for _, h := range b.Set.Holdings {
		if !sums[h.Symbol].Equal(h.Quantity) {
			return fmt.Errorf("%w: snapshot %d holds %s shares of %s, but its books hold %s",
				ErrCorrupt, b.Set.ID, h.Quantity, h.Symbol, sums[h.Symbol])
		}
		delete(sums, h.Symbol)
	}
	for sym := range sums {
		return fmt.Errorf("%w: snapshot %d's books hold %s, which the snapshot does not", ErrCorrupt, b.Set.ID, sym)
	}
	return nil
}

func (b *Books) readCash(ctx context.Context, q Querier) error {
	rows, err := q.QueryContext(ctx, `SELECT strategy, amount FROM book_cash
		 WHERE cash_id = ? AND revision = (SELECT max(revision) FROM book_cash WHERE cash_id = ?)`, b.Cash.ID, b.Cash.ID)
	if err != nil {
		return fmt.Errorf("holdings: reading the books' cash %d: %w", b.Cash.ID, err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	sum := money.Money{}
	for rows.Next() {
		var (
			strategy string
			amount   money.Money
		)
		if err := rows.Scan(&strategy, &amount); err != nil {
			return fmt.Errorf("holdings: reading the books' cash %d: %w", b.Cash.ID, err)
		}
		b.cash[strategy] = amount
		sum = sum.Add(amount)
		n++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("holdings: reading the books' cash %d: %w", b.Cash.ID, err)
	}
	if n == 0 {
		b.cash[Unassigned] = b.Cash.Amount
		return nil
	}
	if !sum.Equal(b.Cash.Amount) {
		return fmt.Errorf("%w: cash reading %d is %s, but its books hold %s", ErrCorrupt, b.Cash.ID, b.Cash.Amount, sum)
	}
	return nil
}

func (b *Books) put(strategy string, h Holding) {
	if b.held[strategy] == nil {
		b.held[strategy] = map[string]Holding{}
	}
	b.held[strategy][h.Symbol] = h
}

// Names lists the books that hold shares or cash, strategies in name order
// and the unassigned book last.
func (b Books) Names() []string {
	seen := map[string]bool{}
	for name, byStock := range b.held {
		if len(byStock) > 0 {
			seen[name] = true
		}
	}
	for name, c := range b.cash {
		if !c.IsZero() {
			seen[name] = true
		}
	}
	names := slices.Collect(maps.Keys(seen))
	slices.SortFunc(names, func(x, y string) int {
		switch {
		case x == y:
			return 0
		case x == Unassigned:
			return 1
		case y == Unassigned:
			return -1
		}
		return strings.Compare(x, y)
	})
	return names
}

// Holdings returns the book's holdings in symbol order.
func (b Books) Holdings(strategy string) []Holding {
	return sortedHoldings(b.held[strategy])
}

// Find returns the book's holding of symbol.
func (b Books) Find(strategy, symbol string) (Holding, bool) {
	h, ok := b.held[strategy][symbol]
	return h, ok
}

// SellCost is the average cost per share of the qty shares a sell of
// symbol for strategy takes, as Book.Sell takes them: the strategy's own
// first, then the unassigned book's for the rest, each at its own average
// cost. ok is false when the two books together cannot cover qty.
func (b Books) SellCost(strategy, symbol string, qty money.Quantity) (cost money.Money, ok bool) {
	own, _ := b.Find(strategy, symbol)
	var spare Holding
	if strategy != Unassigned {
		spare, _ = b.Find(Unassigned, symbol)
	}
	if qty.IsZero() || own.Quantity.Add(spare.Quantity).Cmp(qty) < 0 {
		return money.Money{}, false
	}
	fromOwn := qty
	if own.Quantity.Cmp(qty) < 0 {
		fromOwn = own.Quantity
	}
	fromSpare, _ := qty.Sub(fromOwn)
	total := own.AverageCost.Decimal().Mul(fromOwn.Decimal()).Add(spare.AverageCost.Decimal().Mul(fromSpare.Decimal()))
	return money.FromDecimal(total.DivRound(qty.Decimal(), costPlaces)), true
}

// CashOf returns the book's cash.
func (b Books) CashOf(strategy string) money.Money { return b.cash[strategy] }

// Owners lists the books that hold symbol, in the order Names uses.
func (b Books) Owners(symbol string) []string {
	var out []string
	for _, name := range b.Names() {
		if _, ok := b.held[name][symbol]; ok {
			out = append(out, name)
		}
	}
	return out
}

func sortedHoldings(m map[string]Holding) []Holding {
	hs := slices.Collect(maps.Values(m))
	slices.SortFunc(hs, func(x, y Holding) int { return cmp.Compare(x.Symbol, y.Symbol) })
	return hs
}

// Book is the books as fills change them: read from the newest snapshot,
// changed fill by fill, and written back as one new snapshot. The paper
// broker's settlement and the live fills that reconciliation records both use
// it, so a fill changes the records the same way in either mode.
type Book struct {
	held map[string]map[string]Holding
	cash map[string]money.Money
	// read is what ReadBook read, for WriteMoves: the snapshot and cash
	// reading the books belong to (IDs 0 when none) and their totals.
	read Books
}

// ReadBook reads the newest holdings, cash and their books, inside the
// caller's transaction. With nothing recorded, the book is empty.
func ReadBook(ctx context.Context, q Querier) (*Book, error) {
	bs, err := CurrentBooks(ctx, q)
	switch {
	case errors.Is(err, ErrNone):
		return &Book{held: map[string]map[string]Holding{}, cash: map[string]money.Money{}}, nil
	case err != nil:
		return nil, err
	}
	b := &Book{held: bs.held, cash: bs.cash}
	b.read = b.Books()
	b.read.Set, b.read.HasSet, b.read.Cash, b.read.HasCash = bs.Set, bs.HasSet, bs.Cash, bs.HasCash
	return b, nil
}

// NotBeforeRead returns at, or the time of the holdings or cash the book was
// read from when that is later, the earliest time Write takes. It does not
// move past figures read from the broker (SourceImport, SourceReconcile):
// they are not sherwood's own, and may already count what is being written,
// so Write then refuses at.
func (b *Book) NotBeforeRead(at time.Time) time.Time {
	latest := at
	for _, r := range []struct {
		has  bool
		src  Source
		asOf time.Time
	}{{b.read.HasSet, b.read.Set.Source, b.read.Set.AsOf}, {b.read.HasCash, b.read.Cash.Source, b.read.Cash.AsOf}} {
		if !r.has || !r.asOf.After(at) {
			continue
		}
		if r.src == SourceImport || r.src == SourceReconcile {
			return at
		}
		if r.asOf.After(latest) {
			latest = r.asOf
		}
	}
	return latest
}

// Books returns the book's current state, without account-wide snapshot
// details.
func (b *Book) Books() Books {
	held := map[string]map[string]Holding{}
	for name, byStock := range b.held {
		held[name] = maps.Clone(byStock)
	}
	return Books{held: held, cash: maps.Clone(b.cash)}
}

func (b *Book) put(strategy string, h Holding) {
	if b.held[strategy] == nil {
		b.held[strategy] = map[string]Holding{}
	}
	b.held[strategy][h.Symbol] = h
}

// Buy applies a buy of qty shares of symbol at price for strategy, filled on
// date: the strategy's cash falls by the fill's value (below zero if it
// must; the risk check refuses a buy its cash does not cover before it is
// sent), and its holding grows. An add's average cost is (old cost + fill
// value) / new quantity, kept to 6 places, and the holding keeps its Opened
// date.
func (b *Book) Buy(strategy, symbol string, qty money.Quantity, price money.Price, date time.Time) {
	value := price.Mul(qty)
	b.cash[strategy] = b.cash[strategy].Sub(value)
	h, held := b.held[strategy][symbol]
	if !held {
		b.put(strategy, Holding{Symbol: symbol, Quantity: qty, AverageCost: price.Money(), Opened: date})
		return
	}
	total := h.Quantity.Add(qty)
	cost := h.Cost().Add(value).Decimal().DivRound(total.Decimal(), costPlaces)
	h.Quantity, h.AverageCost = total, money.FromDecimal(cost)
	b.put(strategy, h)
}

// Sell applies a sell of qty shares of symbol at price for strategy: the
// shares come out of the strategy's book first and then, for any shortfall,
// out of the unassigned book, and each book's cash rises by the value of the
// shares it gave. A holding goes once no shares are left. The unassigned
// shares cover what a strategy's own book does not because a protective stop
// placed before the books existed carries one strategy's name for every
// share held. It refuses (ErrNotHeld, ErrOversold) a sell the two books
// together cannot cover, and changes nothing then.
func (b *Book) Sell(strategy, symbol string, qty money.Quantity, price money.Price) error {
	own, ownHeld := b.held[strategy][symbol]
	spare, spareHeld := b.held[Unassigned][symbol]
	if strategy == Unassigned {
		spare, spareHeld = Holding{}, false
	}
	if !ownHeld && !spareHeld {
		return fmt.Errorf("%w: %s shares of %s for %s", ErrNotHeld, qty, symbol, strategy)
	}
	avail := own.Quantity.Add(spare.Quantity)
	if avail.Cmp(qty) < 0 {
		return fmt.Errorf("%w: %s shares of %s for %s, but only %s are held", ErrOversold, qty, symbol, strategy, avail)
	}
	fromOwn := qty
	if own.Quantity.Cmp(qty) < 0 {
		fromOwn = own.Quantity
	}
	fromSpare, _ := qty.Sub(fromOwn)
	if !fromOwn.IsZero() {
		b.take(strategy, own, fromOwn, price)
	}
	if !fromSpare.IsZero() {
		b.take(Unassigned, spare, fromSpare, price)
	}
	return nil
}

// ErrNotUnassigned means a move from the unassigned book that it cannot
// cover, or a move to it.
var ErrNotUnassigned = errors.New("holdings: the unassigned book cannot cover the move")

// Assign moves qty shares of symbol from the unassigned book to strategy's,
// at their unassigned average cost; a strategy that already holds the stock
// takes the combined average cost and keeps the earlier opened date. It
// refuses (ErrNotUnassigned) more shares than are unassigned, or a strategy
// named Unassigned, and changes nothing then.
func (b *Book) Assign(strategy, symbol string, qty money.Quantity) error {
	if strategy == Unassigned || strategy == "" {
		return fmt.Errorf("%w: %q is not a strategy", ErrNotUnassigned, strategy)
	}
	spare, held := b.held[Unassigned][symbol]
	if !held || spare.Quantity.Cmp(qty) < 0 || qty.IsZero() {
		return fmt.Errorf("%w: %s shares of %s asked for, %s unassigned", ErrNotUnassigned, qty, symbol, spare.Quantity)
	}
	moved := Holding{Symbol: symbol, Quantity: qty, AverageCost: spare.AverageCost, Opened: spare.Opened}
	left, _ := spare.Quantity.Sub(qty)
	if left.IsZero() {
		delete(b.held[Unassigned], symbol)
	} else {
		spare.Quantity = left
		b.put(Unassigned, spare)
	}
	own, owned := b.held[strategy][symbol]
	if !owned {
		b.put(strategy, moved)
		return nil
	}
	total := own.Quantity.Add(qty)
	cost := own.Cost().Add(moved.Cost()).Decimal().DivRound(total.Decimal(), costPlaces)
	own.Quantity, own.AverageCost = total, money.FromDecimal(cost)
	if moved.Opened.Before(own.Opened) {
		own.Opened = moved.Opened
	}
	b.put(strategy, own)
	return nil
}

// Charge lowers strategy's cash by a fee, such as a crypto fill's.
func (b *Book) Charge(strategy string, fee money.Money) {
	b.cash[strategy] = b.cash[strategy].Sub(fee)
}

// Credit raises strategy's cash by amount, such as a dividend's part. It
// changes the account's total cash, so it is written with Write as a new
// reading.
func (b *Book) Credit(strategy string, amount money.Money) {
	b.cash[strategy] = b.cash[strategy].Add(amount)
}

// MoveCash moves amount of cash from one book to another; either may be the
// unassigned book. A book's cash may go below zero only as far as it already
// is: it refuses (ErrNotUnassigned) a move its source cannot cover.
func (b *Book) MoveCash(from, to string, amount money.Money) error {
	if from == "" || to == "" || from == to || !amount.IsPositive() {
		return fmt.Errorf("%w: moving %s from %q to %q", ErrNotUnassigned, amount, from, to)
	}
	if b.cash[from].Cmp(amount) < 0 {
		return fmt.Errorf("%w: %s holds %s of cash, %s asked for", ErrNotUnassigned, from, b.cash[from], amount)
	}
	b.cash[from] = b.cash[from].Sub(amount)
	b.cash[to] = b.cash[to].Add(amount)
	return nil
}

// take removes qty of h from strategy's book and adds their value to its
// cash. The caller has checked that h holds at least qty.
func (b *Book) take(strategy string, h Holding, qty money.Quantity, price money.Price) {
	b.cash[strategy] = b.cash[strategy].Add(price.Mul(qty))
	left, _ := h.Quantity.Sub(qty)
	if left.IsZero() {
		delete(b.held[strategy], h.Symbol)
		return
	}
	h.Quantity = left
	b.put(strategy, h)
}

// Totals is the account-wide holdings the books add up to, in symbol order:
// each stock's shares summed over its books, at the combined average cost,
// opened on its earliest book's date. A stock held in one book keeps that
// book's average cost exactly.
func (b *Book) Totals() []Holding {
	combined := map[string]Holding{}
	cost := map[string]money.Money{}
	owners := map[string]int{}
	for _, byStock := range b.held {
		for sym, h := range byStock {
			c, seen := combined[sym]
			if !seen {
				combined[sym] = h
			} else {
				c.Quantity = c.Quantity.Add(h.Quantity)
				if h.Opened.Before(c.Opened) {
					c.Opened = h.Opened
				}
				combined[sym] = c
			}
			cost[sym] = cost[sym].Add(h.Cost())
			owners[sym]++
		}
	}
	for sym, c := range combined {
		if owners[sym] > 1 {
			c.AverageCost = money.FromDecimal(cost[sym].Decimal().DivRound(c.Quantity.Decimal(), costPlaces))
			combined[sym] = c
		}
	}
	return sortedHoldings(combined)
}

// TotalCash is the account-wide cash the books add up to.
func (b *Book) TotalCash() money.Money {
	sum := money.Money{}
	for _, c := range b.cash {
		sum = sum.Add(c)
	}
	return sum
}

// Write records the book as a new holdings snapshot and cash reading, both
// with source src as of at, with every book's rows, inside the caller's
// transaction.
func (b *Book) Write(ctx context.Context, tx Execer, src Source, at time.Time) (Set, Cash, error) {
	set, err := Replace(ctx, tx, src, at, b.Totals())
	if err != nil {
		return Set{}, Cash{}, err
	}
	cash, err := RecordCash(ctx, tx, src, at, b.TotalCash())
	if err != nil {
		return Set{}, Cash{}, err
	}
	if err := b.writeBooks(ctx, tx, set.ID, cash.ID, 0); err != nil {
		return Set{}, Cash{}, err
	}
	return set, cash, nil
}

// ErrMoveChangesTotals means WriteMoves was asked to record a change to the
// account's totals, which only a fill or an import makes.
var ErrMoveChangesTotals = errors.New("holdings: a move between books may not change the account's holdings or cash")

// WriteMoves records moves between books (Assign, MoveCash) as the next
// revision of the newest snapshot's and cash reading's books, inside the
// caller's transaction; it writes no new snapshot, because the account's
// totals have not changed. The book must have been read with ReadBook in
// the same transaction. It refuses (ErrMoveChangesTotals) a book whose totals
// differ from what was read, and (ErrNone) one with nothing recorded.
func (b *Book) WriteMoves(ctx context.Context, tx Execer) error {
	if !b.read.HasSet && !b.read.HasCash {
		return fmt.Errorf("%w: no holdings or cash to move between books", ErrNone)
	}
	was := &Book{held: b.read.held, cash: b.read.cash}
	if !slices.EqualFunc(was.Totals(), b.Totals(), func(x, y Holding) bool {
		return x.Symbol == y.Symbol && x.Quantity.Equal(y.Quantity)
	}) || !was.TotalCash().Equal(b.TotalCash()) {
		return ErrMoveChangesTotals
	}
	var setID, cashID int64
	if b.read.HasSet {
		setID = b.read.Set.ID
	}
	if b.read.HasCash {
		cashID = b.read.Cash.ID
	}
	return b.writeBooks(ctx, tx, setID, cashID, -1)
}

// writeBooks writes every book's rows for the snapshot and cash reading
// (either may be 0 for none) as revision rev, or as the next revision when
// rev is -1.
func (b *Book) writeBooks(ctx context.Context, tx Execer, setID, cashID int64, rev int64) error {
	if setID != 0 {
		hr := rev
		if hr < 0 {
			if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(revision), -1) + 1 FROM book_holdings WHERE snapshot_id = ?`,
				setID).Scan(&hr); err != nil {
				return fmt.Errorf("holdings: reading the books' revision: %w", err)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(b.held)) {
			for _, h := range sortedHoldings(b.held[name]) {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO book_holdings (snapshot_id, revision, strategy, symbol, quantity, average_cost, opened_on)
					 VALUES (?, ?, ?, ?, ?, ?, ?)`,
					setID, hr, name, h.Symbol, h.Quantity, h.AverageCost, store.FormatDate(h.Opened)); err != nil {
					return fmt.Errorf("holdings: recording %s's %s: %w", name, h.Symbol, err)
				}
			}
		}
	}
	if cashID == 0 {
		return nil
	}
	cr := rev
	if cr < 0 {
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(revision), -1) + 1 FROM book_cash WHERE cash_id = ?`,
			cashID).Scan(&cr); err != nil {
			return fmt.Errorf("holdings: reading the books' revision: %w", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.cash)) {
		if b.cash[name].IsZero() && name != Unassigned {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO book_cash (cash_id, revision, strategy, amount) VALUES (?, ?, ?, ?)`, cashID, cr, name, b.cash[name]); err != nil {
			return fmt.Errorf("holdings: recording %s's cash: %w", name, err)
		}
	}
	return nil
}

// rebase carries the strategies' books over onto a new account-wide reading
// (an import from the broker): each strategy keeps its shares and cash, and
// whatever the reading holds beyond them is unassigned, at the reading's own
// average cost. It refuses (ErrBooksExceed) a reading that holds fewer shares
// of a stock, or less cash, than the strategies own.
func (b *Book) rebase(hs []Holding, cash money.Money) (*Book, error) {
	out := &Book{held: map[string]map[string]Holding{}, cash: map[string]money.Money{}}
	reading := map[string]Holding{}
	for _, h := range hs {
		reading[h.Symbol] = h
	}
	owned := map[string]money.Quantity{}
	for name, byStock := range b.held {
		if name == Unassigned {
			continue
		}
		for sym, h := range byStock {
			owned[sym] = owned[sym].Add(h.Quantity)
			out.put(name, h)
		}
	}
	for _, sym := range slices.Sorted(maps.Keys(owned)) {
		r, ok := reading[sym]
		if !ok || r.Quantity.Cmp(owned[sym]) < 0 {
			return nil, fmt.Errorf("%w: the strategies own %s shares of %s, but the reading holds %s",
				ErrBooksExceed, owned[sym], sym, r.Quantity)
		}
	}
	for _, h := range hs {
		rest, _ := h.Quantity.Sub(owned[h.Symbol])
		if rest.IsZero() {
			continue
		}
		h.Quantity = rest
		out.put(Unassigned, h)
	}
	spent := money.Money{}
	for name, c := range b.cash {
		if name == Unassigned {
			continue
		}
		out.cash[name] = c
		spent = spent.Add(c)
	}
	rest := cash.Sub(spent)
	if rest.IsNegative() && !cash.IsNegative() {
		return nil, fmt.Errorf("%w: the strategies own %s of cash, but the reading has %s", ErrBooksExceed, spent, cash)
	}
	out.cash[Unassigned] = rest
	return out, nil
}

// Positions returns each book's shares of each stock and its cash, by book
// name, for the risk check (risk.NewBooks).
func (b Books) Positions() (map[string]map[string]money.Quantity, map[string]money.Money) {
	held := map[string]map[string]money.Quantity{}
	cash := map[string]money.Money{}
	for _, name := range b.Names() {
		shares := map[string]money.Quantity{}
		for _, h := range b.Holdings(name) {
			shares[h.Symbol] = h.Quantity
		}
		held[name], cash[name] = shares, b.CashOf(name)
	}
	return held, cash
}

// CurrentPositions is the current books' Positions. With nothing recorded
// yet every book is empty, so both maps are empty, never nil.
func CurrentPositions(ctx context.Context, q Querier) (map[string]map[string]money.Quantity, map[string]money.Money, error) {
	b, err := CurrentBooks(ctx, q)
	switch {
	case errors.Is(err, ErrNone):
		return map[string]map[string]money.Quantity{}, map[string]money.Money{}, nil
	case err != nil:
		return nil, nil, err
	}
	held, cash := b.Positions()
	return held, cash, nil
}
