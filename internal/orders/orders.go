package orders

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// Type is how an order is sent.
type Type string

// The order types.
const (
	// DayLimitBuy is a day buy order with a limit price.
	DayLimitBuy Type = "day_limit_buy"
	// Stop is a protective stop resting at the broker.
	Stop Type = "stop"
	// SellAtOpen is a sell made at the next open.
	SellAtOpen Type = "sell_at_open"
	// LimitSell is a scheduled strategy's trim or exit, a sell with a limit
	// price sent at one of its runs: outside the regular session the broker
	// takes limit orders only.
	LimitSell Type = "limit_sell"
)

// TypeFor is the order type a signal kind is sent as at the default 09:35
// send: buys and adds are day limit buys, protective sells are stops, trims
// and ordinary exits sell at the open. The schema holds the same rule. At a
// strategy's run a trim or exit is a LimitSell instead (New.Type).
func TypeFor(k signals.Kind) Type {
	switch k {
	case signals.KindBuy, signals.KindAdd:
		return DayLimitBuy
	case signals.KindStopSell:
		return Stop
	default:
		return SellAtOpen
	}
}

// Actor is who or what changed an order.
type Actor string

// The actors.
const (
	// Proposer: the step that turns signals into orders.
	Proposer Actor = "proposer"
	// Risk: the risk check.
	Risk Actor = "risk"
	// Operator: you, from an approval device.
	Operator Actor = "operator"
	// Automatic: your standing approval, for an order you had not declined
	// when its send came (limits.Automatic).
	Automatic Actor = "automatic"
	// StopSwitch: the stop switch.
	StopSwitch Actor = "stop_switch"
	// Execution: the execution layer sending orders.
	Execution Actor = "execution"
	// Broker: the broker adapter's answer or a fill it reported.
	Broker Actor = "broker"
	// Reconciliation: reconciliation settling an order by looking it up.
	Reconciliation Actor = "reconciliation"
	// Expiry: the end of a trading day.
	Expiry Actor = "expiry"
	// ModeChange: a start in another trading mode than the order was made in.
	ModeChange Actor = "mode_change"
)

var actorText = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

// Errors.
var (
	// ErrInvalid wraps a refused argument: a malformed order, change or fill.
	// Nothing is written.
	ErrInvalid = errors.New("orders: invalid")
	// ErrNotFound means no order has that id or key.
	ErrNotFound = errors.New("orders: no such order")
	// ErrOverfill means a fill would take an order past its quantity.
	ErrOverfill = errors.New("orders: fill exceeds the order's quantity")
	// ErrCorrupt means a stored order's history does not replay to its state.
	ErrCorrupt = errors.New("orders: stored history is inconsistent")
)

// Order is an order record.
type Order struct {
	ID int64
	// Key is signals.Key(Strategy, Symbol, Side, Kind, Date).
	Key      string
	Strategy string
	Symbol   string
	// Date is the trading date the order was made for, midnight Eastern.
	Date     time.Time
	Side     signals.Side
	Kind     signals.Kind
	Type     Type
	Quantity money.Quantity
	// Price is the limit of a DayLimitBuy or the stop of a Stop; nil for a
	// SellAtOpen.
	Price *money.Price
	State State
	// Reason is the rule's reason from the signal.
	Reason string
	// Verdict is the newest risk verdict, or "" before the first check.
	Verdict      string
	StrategyHash string
	Created      time.Time
	Updated      time.Time
	// SendAt is the run of its strategy's schedule the order goes out at,
	// or nil for an order of the default schedule, sent at 09:35 ET.
	SendAt *time.Time
	// Overrides names the risk checks whose limits you chose to go over when
	// you approved the order (risk.Order.Override). It is empty again once the
	// order is declined or waits.
	Overrides []string
}

// Scheduled reports whether the order goes out at one of its strategy's
// runs rather than the default 09:35 send.
func (o Order) Scheduled() bool { return o.SendAt != nil }

// Protective reports whether the order is a protective sell.
func (o Order) Protective() bool { return o.Kind == signals.KindStopSell }

// New is what Create needs to make an order from a signal.
type New struct {
	Strategy string
	Symbol   string
	// Date is the trading date; only its Eastern calendar date is kept.
	Date     time.Time
	Kind     signals.Kind
	Quantity money.Quantity
	// Price is required for a buy or add (the limit) and a stop_sell (the
	// stop), and must be nil for any other sell.
	Price        *money.Price
	Reason       string
	StrategyHash string
	// SendAt is the run the order goes out at, for a strategy that sets its
	// own runs; nil for the default 09:35 send.
	SendAt *time.Time
	// Run is the run that made a scheduled order; its key carries it (see
	// signals.RunKey). It is set exactly when SendAt is.
	Run *time.Time
	// Hand is set for an order you placed by hand: the one-time token of the
	// form you placed it from. Its key is a hand key (HandKey), so posting
	// the form twice finds the first order, and a hand order never takes the
	// key of a rule's order for the same stock and day.
	Hand string
	// Rebalance is the id of the rebalance the order is for, or 0. Its key
	// is then a rebalance key (RebalanceKey), so running a day again finds
	// the order and it never takes the key of a rule's.
	Rebalance int64
}

// Key is the order's idempotency key: its signal's key, or the hand or
// rebalance key of an order no signal made.
func (n New) Key() string {
	if n.Hand != "" {
		return HandKey(n.Strategy, n.Symbol, n.Kind, n.Date, n.Hand)
	}
	if n.Rebalance != 0 {
		return RebalanceKey(n.Strategy, n.Symbol, n.Kind, n.Date, n.Rebalance)
	}
	if n.Run != nil {
		return signals.RunKey(n.Strategy, n.Symbol, n.Kind.Side(), n.Kind, n.Date, *n.Run)
	}
	return signals.Key(n.Strategy, n.Symbol, n.Kind.Side(), n.Kind, n.Date)
}

// HandKey is the key of an order placed by hand: a SHA-256 over "hand", the
// strategy, stock, side, kind and trading date, and the form's one-time
// token.
func HandKey(strategy, symbol string, kind signals.Kind, date time.Time, token string) string {
	return keyOf("hand", strategy, symbol, kind, date, token)
}

// RebalanceKey is the key of an order made for a rebalance: as HandKey, over
// "rebalance" and the rebalance's id.
func RebalanceKey(strategy, symbol string, kind signals.Kind, date time.Time, id int64) string {
	return keyOf("rebalance", strategy, symbol, kind, date, strconv.FormatInt(id, 10))
}

func keyOf(source, strategy, symbol string, kind signals.Kind, date time.Time, token string) string {
	b, err := json.Marshal([]string{source, strategy, symbol, string(kind.Side()), string(kind),
		clock.DateOf(date).Format(clock.DateLayout), token})
	if err != nil {
		panic("orders: encoding a key: " + err.Error()) // a slice of strings always encodes
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Type is how the order is sent: TypeFor its kind, except that a trim or
// exit sent at a run is a LimitSell, and so is a coin's protective sell: a
// coin has no resting stop at the broker, so its stop rules are checked at
// each run and a stop that is hit sells at once with a limit.
func (n New) Type() Type {
	t := TypeFor(n.Kind)
	if (t == SellAtOpen && n.SendAt != nil) || (t == Stop && coins.IsSymbol(n.Symbol)) {
		return LimitSell
	}
	return t
}

var (
	symbolText = regexp.MustCompile(`^[A-Z][A-Z0-9]*([.-][A-Z0-9]+)?$`)
	hashText   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (n New) check() error {
	switch {
	case n.Strategy == "":
		return fmt.Errorf("%w: no strategy", ErrInvalid)
	case coins.IsSymbol(n.Symbol):
		c, ok := coins.Of(n.Symbol)
		switch {
		case !ok:
			return fmt.Errorf("%w: %s is not on the allowed coin list", ErrInvalid, n.Symbol)
		case n.SendAt == nil:
			return fmt.Errorf("%w: a coin's order goes out at one of its strategy's runs", ErrInvalid)
		}
		if err := c.Policy().Check(n.Quantity); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	case len(n.Symbol) > 10 || !symbolText.MatchString(n.Symbol):
		return fmt.Errorf("%w: %q is not a stock symbol", ErrInvalid, n.Symbol)
	case n.Date.IsZero():
		return fmt.Errorf("%w: no trading date", ErrInvalid)
	case !validKind(n.Kind):
		return fmt.Errorf("%w: unknown signal kind %q", ErrInvalid, n.Kind)
	case n.Quantity.IsZero():
		return fmt.Errorf("%w: no shares", ErrInvalid)
	case n.Reason == "":
		return fmt.Errorf("%w: no reason", ErrInvalid)
	case !hashText.MatchString(n.StrategyHash):
		return fmt.Errorf("%w: strategy hash %q is not hex SHA-256", ErrInvalid, n.StrategyHash)
	}
	if len(n.Hand) > 200 {
		return fmt.Errorf("%w: a hand order's token is too long", ErrInvalid)
	}
	if n.Hand != "" && n.SendAt != nil {
		return fmt.Errorf("%w: an order placed by hand goes out at the 09:35 send", ErrInvalid)
	}
	if n.Rebalance != 0 && (n.Hand != "" || n.SendAt != nil) {
		return fmt.Errorf("%w: a rebalance's order goes out at the 09:35 send, and is not placed by hand", ErrInvalid)
	}
	if (n.SendAt == nil) != (n.Run == nil) {
		return fmt.Errorf("%w: a scheduled order needs both the run that made it and the run it goes out at", ErrInvalid)
	}
	needsPrice := n.Type() != SellAtOpen
	if needsPrice && n.Price == nil {
		return fmt.Errorf("%w: a %s order needs a price", ErrInvalid, n.Type())
	}
	if !needsPrice && n.Price != nil {
		return fmt.Errorf("%w: a %s order takes no price", ErrInvalid, SellAtOpen)
	}
	if n.Price != nil && n.Price.IsZero() {
		return fmt.Errorf("%w: a price of zero", ErrInvalid)
	}
	return nil
}

func validKind(k signals.Kind) bool {
	switch k {
	case signals.KindBuy, signals.KindAdd, signals.KindTrim, signals.KindSell, signals.KindStopSell:
		return true
	}
	return false
}

// Change is one move of an order's state.
type Change struct {
	To    State
	Actor Actor
	// Reason says why, in plain words. Required.
	Reason string
	// Verdict is the risk check's verdict that came with this change, or "".
	// When set it also becomes the order's Verdict.
	Verdict string
	// At is when the change happened, from the injected clock.
	At time.Time
	// Overrides names the limits your approval goes over (Order.Overrides).
	// Only your own approval may set it.
	Overrides []string
}

func (c Change) check() error {
	switch {
	case !c.To.Valid():
		return fmt.Errorf("%w: unknown state %q", ErrInvalid, c.To)
	case !actorText.MatchString(string(c.Actor)):
		return fmt.Errorf("%w: actor %q", ErrInvalid, c.Actor)
	case c.Reason == "":
		return fmt.Errorf("%w: a change needs a reason", ErrInvalid)
	case c.At.IsZero():
		return fmt.Errorf("%w: a change needs a time", ErrInvalid)
	case len(c.Overrides) > 0 && (c.To != Approved || c.Actor != Operator):
		return fmt.Errorf("%w: only your own approval overrides a limit", ErrInvalid)
	}
	for _, name := range c.Overrides {
		if name == "" || strings.Contains(name, "\n") {
			return fmt.Errorf("%w: a check named %q", ErrInvalid, name)
		}
	}
	return nil
}

// Event is one row of an order's history.
type Event struct {
	ID      int64
	OrderID int64
	// From is "" for the event that created the order.
	From    State
	To      State
	Actor   Actor
	Reason  string
	Verdict string
	At      time.Time
}

// Fill is one fill of an order.
type Fill struct {
	ID      int64
	OrderID int64
	// Date is the trading date the shares filled on, midnight Eastern.
	Date     time.Time
	Quantity money.Quantity
	Price    money.Price
	// Value is Quantity × Price, exactly.
	Value  money.Money
	Reason string
	At     time.Time
	// Cost is a sell's average cost per share of the shares it sold, as
	// the book held them just before; nil for a buy, and for a sell
	// recorded before costs were (task 009).
	Cost *money.Money
	// Fee is what the fill was charged, whole cents: a crypto fill's fee
	// from the fee table (package coins); nil for a fill with none.
	Fee *money.Money
}

// NewFill is what RecordFill needs.
type NewFill struct {
	// Date is the trading date the shares filled on.
	Date     time.Time
	Quantity money.Quantity
	Price    money.Price
	// Reason says why it filled at that price; it is also the history
	// reason when the fill moves the order.
	Reason string
	// Actor moves the order: Broker for a reported fill, Reconciliation for
	// one found by lookup.
	Actor Actor
	At    time.Time
	// Cost is a sell's average cost per share (Fill.Cost), from
	// holdings.Books.SellCost; nil for a buy.
	Cost *money.Money
	// Fee is what the fill was charged (Fill.Fee); nil for none.
	Fee *money.Money
}

// Querier is what the readers need: a *sql.DB (such as store.Reader()) or a
// *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Update runs fn in one transaction on the store's writer and commits it if
// fn returns nil. Don't call it while holding a transaction on the writer:
// that deadlocks.
func Update(ctx context.Context, s *store.Store, fn func(tx *sql.Tx) error) (err error) {
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("orders: starting the write: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("orders: committing: %w", err)
	}
	return nil
}

// Create makes an order in the proposed state, with its first history row,
// on tx (a transaction on the store's writer; the caller commits it). If an
// order with the same key already exists, Create writes nothing and returns
// that order as it stands, with created false: the first order made for a
// key is the one kept.
func Create(ctx context.Context, tx *sql.Tx, n New, actor Actor, at time.Time) (o Order, created bool, err error) {
	if err := n.check(); err != nil {
		return Order{}, false, err
	}
	if !actorText.MatchString(string(actor)) {
		return Order{}, false, fmt.Errorf("%w: actor %q", ErrInvalid, actor)
	}
	if at.IsZero() {
		return Order{}, false, fmt.Errorf("%w: no creation time", ErrInvalid)
	}
	key := n.Key()
	var price, sendAt any
	if n.Price != nil {
		price = *n.Price
	}
	if n.SendAt != nil {
		sendAt = store.FormatTime(*n.SendAt)
	}
	now := store.FormatTime(at)
	res, err := tx.ExecContext(ctx, `INSERT INTO orders
		(idempotency_key, strategy, symbol, trading_date, side, kind, order_type, quantity, price,
		 state, reason, strategy_hash, created_at, updated_at, send_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		key, n.Strategy, n.Symbol, clock.DateOf(n.Date).Format(clock.DateLayout),
		string(n.Kind.Side()), string(n.Kind), string(n.Type()), n.Quantity, price,
		string(Proposed), n.Reason, n.StrategyHash, now, now, sendAt)
	if err != nil {
		return Order{}, false, fmt.Errorf("orders: creating %s %s: %w", n.Kind, n.Symbol, err)
	}
	if rows, err := res.RowsAffected(); err != nil {
		return Order{}, false, fmt.Errorf("orders: creating %s %s: %w", n.Kind, n.Symbol, err)
	} else if rows == 0 {
		o, err := ByKey(ctx, tx, key)
		return o, false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Order{}, false, fmt.Errorf("orders: creating %s %s: %w", n.Kind, n.Symbol, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO order_history
		(order_id, from_state, to_state, actor, reason, at) VALUES (?, NULL, ?, ?, ?, ?)`,
		id, string(Proposed), string(actor), n.Reason, now); err != nil {
		return Order{}, false, fmt.Errorf("orders: recording order %d's creation: %w", id, err)
	}
	o, err = Get(ctx, tx, id)
	return o, true, err
}

// Move changes an order's state on tx (a transaction on the store's writer;
// the caller commits it): it appends the history row and updates the order
// together. A move the state machine does not allow returns a
// *TransitionError wrapping ErrIllegalTransition and writes nothing; the
// caller should roll back and halt trading. Moves to Filled or
// PartiallyFilled are refused with ErrInvalid: use RecordFill, which writes
// the fill with them.
func Move(ctx context.Context, tx *sql.Tx, id int64, c Change) (Order, error) {
	if err := c.check(); err != nil {
		return Order{}, err
	}
	if c.To == Filled || c.To == PartiallyFilled {
		return Order{}, fmt.Errorf("%w: an order becomes %s only through RecordFill", ErrInvalid, c.To)
	}
	o, err := Get(ctx, tx, id)
	if err != nil {
		return Order{}, err
	}
	return move(ctx, tx, o, c)
}

func move(ctx context.Context, tx *sql.Tx, o Order, c Change) (Order, error) {
	if err := check(o.ID, o.Kind, o.State, c.To); err != nil {
		return Order{}, err
	}
	return write(ctx, tx, o, c)
}

// ErrNotYours is Restore's refusal of an order you did not decline yourself.
var ErrNotYours = errors.New("orders: only an order you declined can be taken back")

// Restore takes back your own decline: it moves a declined order to
// awaiting_approval, never straight to approved. It is the one way out of
// declined, so it is not in the state machine's table: Move refuses it. An
// order that expired, or that the stop switch declined, returns ErrNotYours
// and nothing is written.
func Restore(ctx context.Context, tx *sql.Tx, id int64, reason string, at time.Time) (Order, error) {
	o, err := Get(ctx, tx, id)
	if err != nil {
		return Order{}, err
	}
	hist, err := History(ctx, tx, id)
	if err != nil {
		return Order{}, err
	}
	if n := len(hist); o.State != Declined || n == 0 || !hist[n-1].yourDecline() {
		return Order{}, fmt.Errorf("%w: order %d", ErrNotYours, id)
	}
	c := Change{To: AwaitingApproval, Actor: Operator, Reason: reason, At: at}
	if err := c.check(); err != nil {
		return Order{}, err
	}
	return write(ctx, tx, o, c)
}

func (e Event) yourDecline() bool { return e.To == Declined && e.Actor == Operator }

// ErrNotRefused is Reopen's refusal of an order the risk check did not refuse
// as it was proposed.
var ErrNotRefused = errors.New("orders: only an order refused as it was proposed can be reopened")

// Reopen moves an order the risk check refused as it was proposed to
// awaiting_approval, so you can approve it over the limit that refused it. Like
// Restore it is not in the state machine's table. An order refused at its send
// returns ErrNotRefused, since its send has passed.
func Reopen(ctx context.Context, tx *sql.Tx, id int64, reason string, at time.Time) (Order, error) {
	o, err := Get(ctx, tx, id)
	if err != nil {
		return Order{}, err
	}
	ok, err := Reopens(ctx, tx, o)
	if err != nil {
		return Order{}, err
	}
	if !ok {
		return Order{}, fmt.Errorf("%w: order %d", ErrNotRefused, id)
	}
	c := Change{To: AwaitingApproval, Actor: Operator, Reason: reason, At: at}
	if err := c.check(); err != nil {
		return Order{}, err
	}
	return write(ctx, tx, o, c)
}

// Reopens reports whether Reopen would take o.
func Reopens(ctx context.Context, q Querier, o Order) (bool, error) {
	if o.State != Blocked || o.Protective() {
		return false, nil
	}
	hist, err := History(ctx, q, o.ID)
	if err != nil {
		return false, err
	}
	return len(hist) > 0 && hist[len(hist)-1].refusedAtProposal(), nil
}

func (e Event) refusedAtProposal() bool {
	return e.From == Proposed && e.To == Blocked && e.Actor == Risk
}

// write records a move that has been checked.
func write(ctx context.Context, tx *sql.Tx, o Order, c Change) (Order, error) {
	if c.At.Before(o.Updated) {
		return Order{}, fmt.Errorf("%w: change at %s is before the order's last change at %s",
			ErrInvalid, store.FormatTime(c.At), store.FormatTime(o.Updated))
	}
	at := store.FormatTime(c.At)
	var verdict, overrides any
	if c.Verdict != "" {
		verdict = c.Verdict
	}
	switch c.To {
	case Approved, Declined, AwaitingApproval:
		o.Overrides = c.Overrides
	}
	if len(o.Overrides) > 0 {
		overrides = strings.Join(o.Overrides, "\n")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO order_history
		(order_id, from_state, to_state, actor, reason, risk_verdict, at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		o.ID, string(o.State), string(c.To), string(c.Actor), c.Reason, verdict, at); err != nil {
		return Order{}, fmt.Errorf("orders: recording order %d's move to %s: %w", o.ID, c.To, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE orders
		SET state = ?, risk_verdict = coalesce(?, risk_verdict), updated_at = ?, overrides = ? WHERE id = ?`,
		string(c.To), verdict, at, overrides, o.ID); err != nil {
		return Order{}, fmt.Errorf("orders: moving order %d to %s: %w", o.ID, c.To, err)
	}
	o.State = c.To
	if c.Verdict != "" {
		o.Verdict = c.Verdict
	}
	o.Updated = c.At.UTC()
	return o, nil
}

// RecordFill appends a fill to an order on tx (a transaction on the store's
// writer; the caller commits it) and moves the order to Filled when its
// fills reach its quantity, or to PartiallyFilled when they don't yet (an
// order already partially filled stays so, with no new history row). It
// refuses (ErrOverfill) a fill that would take the order past its quantity,
// and returns a *TransitionError if the order's state can't take a fill,
// such as one that was never sent. Nothing is written when it refuses.
func RecordFill(ctx context.Context, tx *sql.Tx, id int64, f NewFill) (Order, Fill, error) {
	switch {
	case f.Date.IsZero():
		return Order{}, Fill{}, fmt.Errorf("%w: a fill needs a trading date", ErrInvalid)
	case f.Quantity.IsZero():
		return Order{}, Fill{}, fmt.Errorf("%w: a fill needs shares", ErrInvalid)
	case f.Price.IsZero():
		return Order{}, Fill{}, fmt.Errorf("%w: a fill needs a price", ErrInvalid)
	case f.Reason == "":
		return Order{}, Fill{}, fmt.Errorf("%w: a fill needs a reason", ErrInvalid)
	}
	o, err := Get(ctx, tx, id)
	if err != nil {
		return Order{}, Fill{}, err
	}
	prior, err := Fills(ctx, tx, id)
	if err != nil {
		return Order{}, Fill{}, err
	}
	total := f.Quantity
	for _, p := range prior {
		total = total.Add(p.Quantity)
	}
	cmp := total.Cmp(o.Quantity)
	to := PartiallyFilled
	if cmp >= 0 {
		to = Filled
	}
	c := Change{To: to, Actor: f.Actor, Reason: f.Reason, At: f.At}
	if err := c.check(); err != nil {
		return Order{}, Fill{}, err
	}
	// A state that can't take a fill is refused as an illegal move before
	// the quantity is looked at.
	if o.State != to {
		if err := check(o.ID, o.Kind, o.State, to); err != nil {
			return Order{}, Fill{}, err
		}
	}
	if cmp > 0 {
		return Order{}, Fill{}, fmt.Errorf("%w: order %d is for %s shares; this fill of %s brings it to %s",
			ErrOverfill, id, o.Quantity, f.Quantity, total)
	}
	if o.State != to {
		if o, err = move(ctx, tx, o, c); err != nil {
			return Order{}, Fill{}, err
		}
	}
	fill := Fill{
		OrderID:  id,
		Date:     clock.DateOf(f.Date),
		Quantity: f.Quantity,
		Price:    f.Price,
		Value:    f.Price.Mul(f.Quantity),
		Reason:   f.Reason,
		At:       f.At.UTC(),
		Cost:     f.Cost,
		Fee:      f.Fee,
	}
	var cost, fee any
	if f.Cost != nil {
		cost = f.Cost.String()
	}
	if f.Fee != nil {
		if !f.Fee.IsCents() || f.Fee.IsNegative() {
			return Order{}, Fill{}, fmt.Errorf("%w: a fee of %s is not whole cents of zero or more", ErrInvalid, f.Fee)
		}
		fee = f.Fee.String()
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO fills
		(order_id, trading_date, quantity, price, value, reason, filled_at, cost, fee) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, fill.Date.Format(clock.DateLayout), fill.Quantity, fill.Price, fill.Value, fill.Reason,
		store.FormatTime(fill.At), cost, fee)
	if err != nil {
		return Order{}, Fill{}, fmt.Errorf("orders: recording a fill of order %d: %w", id, err)
	}
	if fill.ID, err = res.LastInsertId(); err != nil {
		return Order{}, Fill{}, fmt.Errorf("orders: recording a fill of order %d: %w", id, err)
	}
	return o, fill, nil
}

// Replay walks an order's history from its creation and returns the state it
// ends in, checking that each event starts where the last ended and that
// every move is allowed for an order of kind k, or is Restore's. A stored
// order's state always equals Replay of its history.
func Replay(k signals.Kind, history []Event) (State, error) {
	var at State
	for i, e := range history {
		if e.From != at {
			return "", fmt.Errorf("%w: event %d starts at %q, but the order was %q", ErrCorrupt, i, e.From, at)
		}
		if i == 0 {
			if e.To != Proposed {
				return "", fmt.Errorf("%w: the first event goes to %q, not %q", ErrCorrupt, e.To, Proposed)
			}
		} else if e.To == AwaitingApproval && e.Actor == Operator && (history[i-1].yourDecline() || history[i-1].refusedAtProposal()) { //nolint:gosec // i is at least 1 here
			at = e.To
			continue
		} else if err := check(e.OrderID, k, e.From, e.To); err != nil {
			return "", err
		}
		at = e.To
	}
	if at == "" {
		return "", fmt.Errorf("%w: no history", ErrCorrupt)
	}
	return at, nil
}
