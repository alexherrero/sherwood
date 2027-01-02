package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/broker"
	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/halt"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
	"github.com/alexherrero/sherwood/internal/orders"
	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/rebalance"
	"github.com/alexherrero/sherwood/internal/risk"
	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// DefaultCallTimeout bounds one broker call when Config.CallTimeout is zero.
const DefaultCallTimeout = 30 * time.Second

// Config is what the execution layer needs. Every field but CallTimeout is
// required.
type Config struct {
	Store    *store.Store
	Clock    clock.Clock
	Calendar *clock.Calendar
	Adapter  broker.Adapter
	// Checker is the risk check every order passes before it is sent.
	Checker risk.Checker
	Switch  *halt.Switch
	// Strategy is the loaded strategy file: its sectors, watchlist and each
	// strategy's stocks. Its limits, tightened from the phone app, are read
	// afresh for every send (see limits.Effective).
	Strategy *config.Strategy
	Logger   *slog.Logger
	// CallTimeout bounds each broker call; zero means DefaultCallTimeout.
	CallTimeout time.Duration
	// Live says Adapter is the live broker. Then Paper is required when a
	// strategy is marked paper_only: that strategy's orders, cancels and
	// look-ups go to Paper and never to Adapter. In paper mode Adapter is
	// the paper broker and Paper is left nil.
	Live  bool
	Paper broker.Adapter
}

// Errors.
var (
	// ErrNoChecker is New's refusal to build the layer without a risk check.
	ErrNoChecker = errors.New("execution: no risk check: every order must pass one before it is sent")
	// ErrNotOpen is Send's refusal to run outside its session's market
	// hours.
	ErrNotOpen = errors.New("execution: the market is not open for that session")
	// ErrHalted means a broker call failed or gave an answer that halts
	// trading during the run, so the run stopped.
	ErrHalted = errors.New("execution: trading halted during the send")
)

// Executor sends orders, cancels them when the stop switch is thrown and
// reconciles with the broker. One of those runs at a time: each holds mu for
// its whole run, so a cancel never misses an order a send is placing, and a
// reconciliation never compares while orders are moving.
type Executor struct {
	mu       sync.Mutex
	store    *store.Store
	clock    clock.Clock
	calendar *clock.Calendar
	adapter  broker.Adapter
	checker  risk.Checker
	sw       *halt.Switch
	strategy *config.Strategy
	log      *slog.Logger
	timeout  time.Duration
	// paper and paperOnly route the paper_only strategies' orders to the
	// paper broker in live mode; paper is nil otherwise.
	paper     broker.Adapter
	paperOnly map[string]bool
	// live says the adapter is the live broker.
	live bool
}

// New builds the execution layer. It refuses a nil risk check, and any
// other missing part.
func New(cfg Config) (*Executor, error) {
	if cfg.Checker == nil {
		return nil, ErrNoChecker
	}
	switch {
	case cfg.Store == nil:
		return nil, errors.New("execution: no store")
	case cfg.Clock == nil:
		return nil, errors.New("execution: no clock")
	case cfg.Calendar == nil:
		return nil, errors.New("execution: no calendar")
	case cfg.Adapter == nil:
		return nil, errors.New("execution: no broker adapter")
	case cfg.Switch == nil:
		return nil, errors.New("execution: no stop switch")
	case cfg.Strategy == nil:
		return nil, errors.New("execution: no strategy file")
	case cfg.Logger == nil:
		return nil, errors.New("execution: no logger")
	}
	timeout := cfg.CallTimeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	e := &Executor{store: cfg.Store, clock: cfg.Clock, calendar: cfg.Calendar, adapter: cfg.Adapter,
		checker: cfg.Checker, sw: cfg.Switch, strategy: cfg.Strategy, log: cfg.Logger, timeout: timeout,
		paperOnly: map[string]bool{}, live: cfg.Live}
	for _, def := range cfg.Strategy.Strategies {
		if def.PaperOnly {
			e.paperOnly[def.Name] = true
		}
	}
	if cfg.Live {
		if len(e.paperOnly) > 0 && cfg.Paper == nil {
			return nil, errors.New("execution: a strategy is paper_only, but live mode was given no paper broker for it")
		}
		e.paper = cfg.Paper
	}
	return e, nil
}

// onPaper reports whether o's strategy is kept on the paper broker while
// Adapter is the live one: it is marked paper_only, and live trading is on.
func (e *Executor) onPaper(o orders.Order) bool {
	return e.paper != nil && e.paperOnly[o.Strategy]
}

// adapterFor is the broker o goes to: the paper broker for a paper_only
// strategy in live mode, Adapter otherwise. New refuses live mode with a
// paper_only strategy and no paper broker, so such a strategy's order never
// reaches the live adapter.
func (e *Executor) adapterFor(o orders.Order) (broker.Adapter, error) {
	if e.onPaper(o) {
		return e.paper, nil
	}
	return e.adapter, nil
}

// Result is what one Send did.
type Result struct {
	Session time.Time
	// Sent are the orders the broker accepted, in the order they were sent.
	Sent []orders.Order
	// Blocked are the orders the risk check refused.
	Blocked []orders.Order
	// Held are approved buys and sells the stop switch kept back.
	Held []orders.Order
	// Automatic counts the orders your standing approval approved: no one
	// had declined them when their send came.
	Automatic int
	// Waiting are orders still waiting for approval that the send left alone.
	Waiting []orders.Order
	// Called are resting stops called off, and approved stops set aside
	// because another order became the holding's one stop.
	Called []orders.Order
}

// Send works the session's approved orders; see the package comment. It
// returns ErrNotOpen outside the session's market hours, and an error
// wrapping ErrHalted when a broker call halted trading; the Result says what
// was done before that.
func (e *Executor) Send(ctx context.Context, session time.Time) (*Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	session = clock.DateOf(session)
	sess, err := e.calendar.Session(session)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	if now := e.clock.Now(); now.Before(sess.Open) || !now.Before(sess.Close) {
		return nil, fmt.Errorf("%w: %s", ErrNotOpen, session.Format(clock.DateLayout))
	}
	r, err := e.load(ctx, session, sendScope{label: "the 09:35 send",
		takes: func(o orders.Order) bool { return !o.Scheduled() }})
	if err != nil {
		return nil, err
	}
	res := &Result{Session: session}
	r.res = res
	if err := r.work(ctx); err != nil {
		return res, err
	}
	return res, nil
}

// sendScope says which approved orders a send works.
type sendScope struct {
	// label names the send in evidence, such as "the 09:35 send".
	label string
	// takes says whether an approved order of the session is the send's.
	takes func(orders.Order) bool
	// strategy, when set, is the one strategy whose books are restopped
	// (a scheduled run's send); otherwise every book is.
	strategy string
	// run is the scheduled run a send is for, or nil for the 09:35 send.
	run *time.Time
	// prices, for a run, are its checked prices: the risk check's last
	// closes.
	prices map[string]money.Price
	// market is the run's strategy's market; a crypto run's session is a
	// calendar day.
	market clock.Market
}

// run is one Send's working state.
type run struct {
	e       *Executor
	session time.Time
	prev    time.Time
	scope   sendScope
	res     *Result
	snap    risk.Snapshot
	closes  map[string]money.Price
	// held is the account's shares, less the session's sells sent so far.
	held map[string]money.Quantity
	// owned is each book's shares, less the session's sells sent so far.
	owned map[book]money.Quantity
	// sells, stops and buys are the session's approved orders, with those
	// still waiting for approval after the approved ones (see claim).
	sells, stops, buys []orders.Order
	// yours are the buys of this send that you approved.
	yours []orders.Order
	// resting are each book's stops resting at the broker.
	resting map[book][]orders.Order
	// suggested is the highest stop the strategy's stop rules gave each of
	// its holdings at the previous close.
	suggested map[book]money.Price
	// lost is the price of each book's newest sent stop when the broker
	// cancelled or expired it (reconciliation found it gone without
	// filling) and no stop has been sent for the book since: the stop that
	// replaces it is never lower.
	lost map[book]money.Price
	// leftover is, for each stock, the highest price of the stops resting
	// or lost for more shares than their book owns: stops placed before
	// the books existed, carrying one strategy's name for every share. The
	// unassigned book's stop is never lower, so the shares it takes over
	// stay as well protected as they were.
	leftover map[string]money.Price
	// noStops is set while you have cancelled the protective stops from
	// the phone app: no stop is placed or raised until the switch is reset.
	noStops bool
	// strategy is the strategy file with the watchlist in force applied,
	// so a strategy that opts in to the watchlist covers its added stocks.
	strategy *config.Strategy
}

// book names one strategy's holding of one stock: the unit that keeps its
// own resting stop.
type book struct {
	strategy, symbol string
}

func bookOf(o orders.Order) book { return book{o.Strategy, o.Symbol} }

func (b book) less(c book) bool {
	if b.symbol != c.symbol {
		return b.symbol < c.symbol
	}
	return b.strategy < c.strategy
}

// covers is the shares the stops cover together.
func covers(stops []orders.Order) money.Quantity {
	var n money.Quantity
	for _, o := range stops {
		n = n.Add(o.Quantity)
	}
	return n
}

// load reads everything the run needs.
func (e *Executor) load(ctx context.Context, session time.Time, scope sendScope) (*run, error) {
	q := e.store.Reader()
	market := scope.market
	if market == "" {
		market = clock.Stocks
	}
	prev, err := e.calendar.DayBefore(market, session)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	r := &run{e: e, session: session, prev: prev, scope: scope, held: map[string]money.Quantity{},
		owned: map[book]money.Quantity{}, resting: map[book][]orders.Order{}, suggested: map[book]money.Price{},
		leftover: map[string]money.Price{}}

	set, err := holdings.Current(ctx, q)
	if err != nil && !errors.Is(err, holdings.ErrNone) {
		return nil, fmt.Errorf("execution: %w", err)
	}
	for _, h := range set.Holdings {
		r.held[h.Symbol] = h.Quantity
	}
	switch books, err := holdings.CurrentBooks(ctx, q); {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return nil, fmt.Errorf("execution: %w", err)
	default:
		for _, name := range books.Names() {
			for _, h := range books.Holdings(name) {
				r.owned[book{name, h.Symbol}] = h.Quantity
			}
		}
	}
	var cash money.Money
	switch c, err := holdings.LatestCash(ctx, q); {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return nil, fmt.Errorf("execution: %w", err)
	default:
		cash = c.Amount
	}
	bookHeld, bookCash, err := holdings.CurrentPositions(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	paused, err := books.Paused(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	if r.closes, err = prices.LatestCloses(ctx, q, prev); err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	// Each strategy's daily loss is measured from the closes of the trading
	// day before prev to prev's.
	before, err := e.calendar.DayBefore(market, prev)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	prior, err := prices.LatestCloses(ctx, q, before)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	if scope.run != nil {
		// At a run the last closes are the run's checked prices, and the
		// daily loss is measured from the previous trading day's closes.
		prior, r.closes, before = r.closes, scope.prices, prev
	}
	bought, err := orders.CoinsBought(ctx, q, before)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}

	day, err := orders.ForDate(ctx, q, session)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	stopped, err := orders.CoinsStoppedOn(ctx, q, session)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	var dayOrders []risk.DayOrder
	var waitingSells, waitingBuys []orders.Order
	for _, o := range append(day, stopped...) {
		auto, err := unasked(ctx, q, o)
		if err != nil {
			return nil, fmt.Errorf("execution: %w", err)
		}
		if o.State == orders.Approved && !auto && scope.takes(o) {
			switch o.Type {
			case orders.SellAtOpen, orders.LimitSell:
				r.sells = append(r.sells, o)
			case orders.Stop:
				r.stops = append(r.stops, o)
			default:
				r.buys = append(r.buys, o)
			}
			continue
		}
		if auto && scope.takes(o) {
			if o.Side == signals.SideSell {
				waitingSells = append(waitingSells, o)
			} else {
				waitingBuys = append(waitingBuys, o)
			}
			continue
		}
		counts, err := r.counts(ctx, q, o)
		if err != nil {
			return nil, err
		}
		if counts {
			dayOrders = append(dayOrders, r.dayOrder(o))
		}
	}
	// What you approved goes before what goes without a tap, so an automatic
	// buy never takes your own buy's place in the day's limits. Sells go before
	// buys all the same, so an automatic sell is checked with your buys counted
	// (see sell). This holds within one send: strategies that send at other
	// times take the day's limits in the order their sends come.
	r.yours = slices.Clone(r.buys)
	r.sells, r.buys = append(r.sells, waitingSells...), append(r.buys, waitingBuys...)
	open, err := orders.InState(ctx, q, orders.Accepted, orders.PartiallyFilled)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	for _, o := range open {
		if o.Type == orders.Stop {
			r.resting[bookOf(o)] = append(r.resting[bookOf(o)], o)
		}
	}
	if err := r.lessCoinSells(ctx, q); err != nil {
		return nil, err
	}
	if r.lost, err = lostStops(ctx, q); err != nil {
		return nil, err
	}
	for b, rest := range r.resting {
		if covers(rest).Cmp(r.owned[b]) > 0 {
			for _, o := range rest {
				r.raiseLeftover(b.symbol, o.Price)
			}
		}
	}
	for b, p := range r.lost {
		if r.owned[b].IsZero() {
			r.raiseLeftover(b.symbol, &p)
		}
	}
	sugg, err := signals.LoadSuggestions(ctx, q, prev)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	for _, s := range sugg {
		if s.Stop == nil {
			continue
		}
		b := book{s.Strategy, s.Symbol}
		if cur, ok := r.suggested[b]; !ok || s.Stop.Cmp(cur) > 0 {
			r.suggested[b] = *s.Stop
		}
	}

	// The account is read so a broker that is not answering halts trading
	// before anything is sent; its value is not measured against.
	if _, err := call(ctx, e.timeout, e.adapter.Account); err != nil {
		return nil, e.brokerFailed(ctx, "Reading the account before "+scope.label+" failed: "+err.Error(), err)
	}
	healthy := true
	if h, ok := e.adapter.(broker.Health); ok {
		healthy = h.Healthy()
	}
	lim, err := limits.Effective(ctx, q, e.strategy)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	own, err := limits.StrategiesInForce(ctx, q, e.strategy)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	// The watchlist in force: the file's, plus the phone's additions.
	watched, err := limits.Watchlist(ctx, q, e.strategy)
	if err != nil {
		return nil, fmt.Errorf("execution: %w", err)
	}
	r.strategy = e.strategy.WithWatchlist(watched)
	r.snap = risk.Snapshot{
		Calendar:      e.calendar,
		Limits:        lim,
		Sectors:       e.strategy.Sectors,
		Watchlist:     watched,
		Cash:          cash,
		Books:         risk.NewBooks(e.strategy, own, bookHeld, bookCash, bought, books.Reasons(paused)),
		LastCloses:    r.closes,
		PriorCloses:   prior,
		DayOrders:     dayOrders,
		BrokerHealthy: healthy,
	}
	return r, nil
}

// lessCoinSells takes the coins that sells already sent have still to fill
// out of the shares held, so no second sell of the same coins passes the risk
// check. The paper broker settles every earlier run's sells before a run
// sends, unanswered ones included, so these are the run's own. A stock needs none of this: its stop rests at the broker and is
// resized before each sell.
func (r *run) lessCoinSells(ctx context.Context, q orders.Querier) error {
	sent, err := orders.InState(ctx, q, orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Unknown)
	if err != nil {
		return fmt.Errorf("execution: %w", err)
	}
	for _, o := range sent {
		if o.Side != signals.SideSell || !coins.IsSymbol(o.Symbol) {
			continue
		}
		left := o.Quantity
		fills, err := orders.Fills(ctx, q, o.ID)
		if err != nil {
			return fmt.Errorf("execution: %w", err)
		}
		for _, f := range fills {
			left, _ = left.Sub(least(f.Quantity, left))
		}
		r.held[o.Symbol], _ = r.held[o.Symbol].Sub(least(left, r.held[o.Symbol]))
	}
	return nil
}

// counts reports whether a session order that is not part of this run counts
// against the day's limits (see risk.DayOrder).
func (r *run) counts(ctx context.Context, q orders.Querier, o orders.Order) (bool, error) {
	switch o.State {
	case orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Filled, orders.Unknown,
		orders.Cancelled, orders.Expired:
	default:
		return false, nil
	}
	mustHaveFilled := o.Protective() || o.State == orders.Cancelled || o.State == orders.Expired
	if !mustHaveFilled {
		return true, nil
	}
	fills, err := orders.Fills(ctx, q, o.ID)
	if err != nil {
		return false, fmt.Errorf("execution: %w", err)
	}
	return len(fills) > 0, nil
}

func riskKind(o orders.Order) risk.Kind {
	if o.Protective() {
		// A coin's protective sell is a limit sell sent at the run that
		// found its price at or below the stop.
		return risk.ProtectiveSell
	}
	switch o.Type {
	case orders.DayLimitBuy:
		return risk.Buy
	case orders.Stop:
		return risk.ProtectiveSell
	default:
		return risk.Sell
	}
}

// dayOrder is o as one of the session's other orders.
func (r *run) dayOrder(o orders.Order) risk.DayOrder {
	d := risk.DayOrder{Strategy: o.Strategy, Symbol: o.Symbol, Kind: riskKind(o), Override: o.Overrides}
	switch {
	case o.Price != nil:
		d.Value = o.Price.Mul(o.Quantity)
	default:
		if c, ok := r.closes[o.Symbol]; ok {
			d.Value = c.Mul(o.Quantity)
		}
	}
	if d.Kind == risk.Buy {
		switch o.State {
		case orders.Approved, orders.Submitted, orders.Accepted, orders.PartiallyFilled, orders.Unknown:
			d.Open = true
		}
	}
	return d
}

// work runs the three steps.
func (r *run) work(ctx context.Context) error {
	on, err := r.switchOn(ctx)
	if err != nil {
		return err
	}
	for _, o := range r.sells {
		// A protective sell goes even while the switch is on: it only
		// ever closes a holding.
		if on && !o.Protective() {
			r.hold(o)
			continue
		}
		o, ok, auto, err := r.claim(ctx, o)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := r.sell(ctx, o, auto); err != nil {
			return err
		}
	}
	if r.noStops {
		r.e.log.Warn("protective stops not placed", "halt_cause", string(halt.StopsCancelled),
			"reason", "you cancelled the protective stops; none is placed until the stop switch is reset")
	} else if err := r.protect(ctx); err != nil {
		return err
	}
	for _, o := range r.buys {
		// The switch may be thrown from the phone while the run works.
		if on, err = r.switchOn(ctx); err != nil {
			return err
		}
		if on {
			r.hold(o)
			continue
		}
		o, ok, _, err := r.claim(ctx, o)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := r.buy(ctx, o); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) switchOn(ctx context.Context) (bool, error) {
	st, err := halt.Active(ctx, r.e.store.Reader())
	if err != nil {
		return false, fmt.Errorf("execution: %w", err)
	}
	r.snap.SwitchOff = !st.On()
	r.noStops = st.Has(halt.StopsCancelled)
	return st.On(), nil
}

// check runs the risk check on o now, with also counted among the day's orders.
func (r *run) check(o orders.Order, qty money.Quantity, also ...risk.DayOrder) risk.Verdict {
	ro := risk.Order{Strategy: o.Strategy, Symbol: o.Symbol, Kind: riskKind(o), Quantity: qty, Session: o.Date,
		SendAt: o.SendAt, Override: o.Overrides}
	if o.Price != nil {
		ro.Price = *o.Price
	}
	snap := r.snap
	snap.Now = r.e.clock.Now()
	snap.Held = maps(r.held)
	snap.DayOrders = append(slices.Clone(r.snap.DayOrders), also...)
	return r.e.checker.Check(ro, snap)
}

func maps(m map[string]money.Quantity) map[string]money.Quantity {
	out := make(map[string]money.Quantity, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// block moves a refused order to blocked.
func (r *run) block(ctx context.Context, o orders.Order, v risk.Verdict) error {
	o, err := r.e.move(ctx, o, orders.Change{To: orders.Blocked, Actor: orders.Risk,
		Reason: "Refused just before sending: " + v.Reason(), Verdict: v.String()})
	if err != nil {
		return err
	}
	r.e.log.Warn("order blocked by the risk check", "order_key", o.Key, "symbol", o.Symbol,
		"side", string(o.Side), "decision", "blocked", "reason", v.Reason())
	r.res.Blocked = append(r.res.Blocked, o)
	return nil
}

// sell sends one ordinary sell, resizing the holding's stop first. One that
// goes without your say (auto) counts the buys you approved that would go, which
// come later, so it never takes their place in the day's limits. A buy the check
// would refuse anyway holds no place, so it never keeps an exit from going.
func (r *run) sell(ctx context.Context, o orders.Order, auto bool) error {
	var also []risk.DayOrder
	if auto {
		for _, b := range r.yours {
			if r.check(b, b.Quantity, also...).Passed() {
				also = append(also, r.dayOrder(b))
			}
		}
	}
	v := r.check(o, o.Quantity, also...)
	if !v.Passed() {
		return r.block(ctx, o, v)
	}
	left, err := r.held[o.Symbol].Sub(o.Quantity)
	if err != nil {
		return fmt.Errorf("execution: order %d: %w", o.ID, err) // the shares-held check passed, so this cannot happen
	}
	r.held[o.Symbol] = left
	for _, b := range r.take(o) {
		if err := r.restop(ctx, b); err != nil {
			return err
		}
	}
	sent, err := r.e.send(ctx, o, v)
	if err != nil {
		return err
	}
	r.snap.DayOrders = append(r.snap.DayOrders, r.dayOrder(sent))
	r.res.Sent = append(r.res.Sent, sent)
	return nil
}

// buy sends one buy.
func (r *run) buy(ctx context.Context, o orders.Order) error {
	v := r.check(o, o.Quantity)
	if r.owned[bookOf(o)].IsZero() {
		// A rebalance only adds to what the strategy owns. Its stop may have
		// sold the stock since the order was made.
		topUp, err := rebalance.Ordered(ctx, r.e.store.Reader(), o.ID)
		if err != nil {
			return fmt.Errorf("execution: %w", err)
		}
		if topUp {
			v.Results = append(v.Results, risk.Result{Check: risk.CheckSharesHeld,
				Detail: fmt.Sprintf("%s no longer holds %s, and a rebalance only buys more of what it holds", o.Strategy, o.Symbol)})
		}
	}
	if !v.Passed() {
		return r.block(ctx, o, v)
	}
	sent, err := r.e.send(ctx, o, v)
	if err != nil {
		return err
	}
	r.snap.DayOrders = append(r.snap.DayOrders, r.dayOrder(sent))
	r.res.Sent = append(r.res.Sent, sent)
	return nil
}

// raiseLeftover raises the stock's leftover stop price to p.
func (r *run) raiseLeftover(sym string, p *money.Price) {
	if p == nil {
		return
	}
	if cur, ok := r.leftover[sym]; !ok || p.Cmp(cur) > 0 {
		r.leftover[sym] = *p
	}
}

// take counts o's shares out of its strategy's book, and any shortfall out
// of the unassigned book (a sell sized before the books existed covers every
// share under one name), and returns the books it changed.
func (r *run) take(o orders.Order) []book {
	own := bookOf(o)
	n := least(o.Quantity, r.owned[own])
	r.owned[own], _ = r.owned[own].Sub(n)
	touched := []book{own}
	short, _ := o.Quantity.Sub(n)
	if !short.IsZero() && own.strategy != holdings.Unassigned {
		spare := book{holdings.Unassigned, o.Symbol}
		r.owned[spare], _ = r.owned[spare].Sub(least(short, r.owned[spare]))
		touched = append(touched, spare)
	}
	return touched
}

func least(a, b money.Quantity) money.Quantity {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

// protect brings every book's resting stop up to date, and sends or sets
// aside the session's approved protective sells. Books whose stops cover
// more shares than they own are worked first: their stops only shrink or go,
// so a stock's stops never cover more shares than are held while the other
// books' stops grow.
func (r *run) protect(ctx context.Context) error {
	seen := map[book]bool{}
	var books []book
	add := func(b book) {
		if !seen[b] {
			seen[b] = true
			books = append(books, b)
		}
	}
	for b, q := range r.owned {
		if !q.IsZero() && r.mine(b) {
			add(b)
		}
	}
	for b := range r.resting {
		if r.mine(b) {
			add(b)
		}
	}
	for _, o := range r.stops {
		add(bookOf(o))
	}
	slices.SortFunc(books, func(a, b book) int {
		switch {
		case a.less(b):
			return -1
		case b.less(a):
			return 1
		}
		return 0
	})
	var shrink, grow []book
	for _, b := range books {
		if covers(r.resting[b]).Cmp(r.owned[b]) > 0 {
			shrink = append(shrink, b)
		} else {
			grow = append(grow, b)
		}
	}
	for _, b := range append(shrink, grow...) {
		if err := r.restop(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

// mine reports whether the send restops b: every book at the 09:35 send,
// only its strategy's at a scheduled run.
func (r *run) mine(b book) bool { return r.scope.strategy == "" || b.strategy == r.scope.strategy }

// restop makes the book's resting stop cover exactly the shares it owns
// now, at the highest stop known, with one stop order. Other books' stops on
// the same stock are left alone.
func (r *run) restop(ctx context.Context, b book) error {
	if coins.IsSymbol(b.symbol) {
		return nil // a coin has no resting stop: its stop rules are checked at each run
	}
	held := r.owned[b]
	rest := r.resting[b]
	var cands, others []orders.Order
	for _, o := range r.stops {
		if bookOf(o) == b {
			cands = append(cands, o)
		} else {
			others = append(others, o)
		}
	}
	r.stops = others // each approved stop is handled once

	var target *money.Price
	raise := func(p *money.Price) {
		if p != nil && (target == nil || p.Cmp(*target) > 0) {
			v := *p
			target = &v
		}
	}
	covered := covers(rest)
	for _, o := range rest {
		raise(o.Price)
	}
	for _, o := range cands {
		raise(o.Price)
	}
	if len(rest) == 0 {
		if p, ok := r.lost[b]; ok {
			raise(&p)
		}
	}
	if p, ok := r.suggested[b]; ok {
		raise(&p)
	}
	if p, ok := r.leftover[b.symbol]; ok && b.strategy == holdings.Unassigned {
		raise(&p)
	}
	if target == nil {
		return nil // nothing rests and no stop is known
	}
	if len(cands) == 0 && len(rest) == 1 && rest[0].Quantity.Equal(held) && rest[0].Price.Equal(*target) {
		return nil // already right
	}

	var carrier *orders.Order
	if !held.IsZero() {
		c, err := r.carrier(ctx, b, held, *target, cands)
		if err != nil {
			return err
		}
		carrier = c
	}
	var v risk.Verdict
	if carrier != nil {
		v = r.check(*carrier, carrier.Quantity)
		if !v.Passed() {
			if err := r.block(ctx, *carrier, v); err != nil {
				return err
			}
			carrier = nil
		}
	}
	// Set aside the approved stops that are not the carrier.
	for _, o := range cands {
		if carrier != nil && o.ID == carrier.ID {
			continue
		}
		why := "Set aside: nothing is left to protect after today's sells."
		if carrier != nil {
			why = fmt.Sprintf("Set aside: order %d is now the one stop for this holding.", carrier.ID)
		} else if !held.IsZero() {
			why = "Set aside: no stop could be sized to the shares held."
		}
		o, err := r.e.move(ctx, o, orders.Change{To: orders.Cancelled, Actor: orders.Execution, Reason: why})
		if err != nil {
			return err
		}
		r.res.Called = append(r.res.Called, o)
	}
	if carrier == nil {
		// Keep what rests if it covers no more than is held; otherwise call
		// it off, because a stop must never cover shares that are not held.
		if covered.Cmp(held) <= 0 {
			if !held.IsZero() {
				r.e.log.Warn("resting stop not resized", "strategy", b.strategy, "symbol", b.symbol, "quantity", covered,
					"reason", "no stop order could be made for the shares held, so the one resting stays")
			}
			return nil
		}
		return r.callOff(ctx, b, rest, "Called off: it covered more shares than will be held.")
	}
	if err := r.callOff(ctx, b, rest, fmt.Sprintf("Replaced by order %d.", carrier.ID)); err != nil {
		return err
	}
	sent, err := r.e.send(ctx, *carrier, v)
	if err != nil {
		return err
	}
	r.resting[b] = []orders.Order{sent}
	r.res.Sent = append(r.res.Sent, sent)
	return nil
}

// callOff cancels each resting stop at the broker, one call each.
func (r *run) callOff(ctx context.Context, b book, rest []orders.Order, why string) error {
	for _, o := range rest {
		o, err := r.e.cancel(ctx, o, orders.Broker, why)
		if err != nil {
			return err
		}
		r.res.Called = append(r.res.Called, o)
	}
	delete(r.resting, b)
	return nil
}

// carrier finds or makes the approved stop order that will be the book's
// one stop: an approved stop for the session with exactly the shares and
// price, or a new one under the book's strategy. Its key (strategy, stock
// and session) allows one new stop per book per session; it returns nil when
// that key is already taken.
func (r *run) carrier(ctx context.Context, b book, held money.Quantity, target money.Price,
	cands []orders.Order) (*orders.Order, error) {
	for _, o := range cands {
		if o.Quantity.Equal(held) && o.Price.Equal(target) {
			return &o, nil
		}
	}
	whose := b.strategy + "'s"
	if b.strategy == holdings.Unassigned {
		whose = "the unassigned"
	}
	var made orders.Order
	var created bool
	err := orders.Update(ctx, r.e.store, func(tx *sql.Tx) error {
		now := r.e.clock.Now()
		n := orders.New{
			Strategy: b.strategy, Symbol: b.symbol, Date: r.session, Kind: signals.KindStopSell,
			Quantity: held, Price: &target, StrategyHash: r.e.strategy.Hash,
			Reason: fmt.Sprintf("Resting stop for all %s shares in %s book, at %s.", held, whose, target),
		}
		if run := r.scope.run; run != nil {
			// At a run the key names the run, so each run may make one.
			n.Run, n.SendAt = run, run
		}
		o, ok, err := orders.Create(ctx, tx, n, orders.Execution, now)
		if err != nil || !ok {
			made, created = o, ok
			return err
		}
		made, err = orders.Move(ctx, tx, o.ID, orders.Change{To: orders.Approved, Actor: orders.Execution,
			Reason: "A protective stop goes without approval.", At: now})
		created = true
		return err
	})
	if err = r.e.sw.OrderError(ctx, err); err != nil {
		return nil, err
	}
	if created {
		return &made, nil
	}
	r.e.log.Warn("no stop order could be made", "strategy", b.strategy, "symbol", b.symbol, "reason",
		"this book's stop order for this stock and session is already taken")
	return nil, nil
}

// lostStops reads, for each book, the price of its newest sent stop order
// when reconciliation found it cancelled or expired at the broker, unless a
// stop has been sent for the book since.
func lostStops(ctx context.Context, q orders.Querier) (map[book]money.Price, error) {
	rows, err := q.QueryContext(ctx, `SELECT strategy, symbol, price FROM orders AS o
		WHERE order_type = 'stop' AND state IN ('cancelled', 'expired') AND price IS NOT NULL
		  AND (SELECT actor FROM order_history WHERE order_id = o.id ORDER BY id DESC LIMIT 1) = ?
		  AND NOT EXISTS (SELECT 1 FROM orders AS n WHERE n.symbol = o.symbol AND n.strategy = o.strategy
		      AND n.order_type = 'stop' AND n.id > o.id
		      AND n.state NOT IN ('proposed', 'awaiting_approval', 'approved', 'declined', 'blocked'))`, string(orders.Reconciliation))
	if err != nil {
		return nil, fmt.Errorf("execution: reading lost stops: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[book]money.Price{}
	for rows.Next() {
		var b book
		var text string
		if err := rows.Scan(&b.strategy, &b.symbol, &text); err != nil {
			return nil, fmt.Errorf("execution: reading lost stops: %w", err)
		}
		p, err := money.ParsePrice(text)
		if err != nil {
			return nil, fmt.Errorf("execution: reading lost stops: %w", err)
		}
		if cur, ok := out[b]; !ok || p.Cmp(cur) > 0 {
			out[b] = p
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("execution: reading lost stops: %w", err)
	}
	return out, nil
}

// call runs one broker call under the time limit.
func call[T any](ctx context.Context, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return fn(cctx)
}

// move makes one change in its own transaction, halting on an illegal one.
func (e *Executor) move(ctx context.Context, o orders.Order, c orders.Change) (orders.Order, error) {
	c.At = e.clock.Now()
	var out orders.Order
	err := orders.Update(ctx, e.store, func(tx *sql.Tx) error {
		var err error
		out, err = orders.Move(ctx, tx, o.ID, c)
		return err
	})
	if err = e.sw.OrderError(ctx, err); err != nil {
		return orders.Order{}, err
	}
	e.log.Info("order moved", "order_key", out.Key, "symbol", out.Symbol, "from_state", string(o.State),
		"state", string(out.State), "reason", c.Reason)
	return out, nil
}

// halt throws a halt and returns an error wrapping ErrHalted and cause.
func (e *Executor) halt(ctx context.Context, c halt.Cause, evidence string, cause error) error {
	_, _, err := e.sw.Throw(ctx, c, evidence)
	return errors.Join(fmt.Errorf("%w: %s", ErrHalted, evidence), cause, err)
}

// SessionExpired opens the evidence of a broker_error halt thrown because
// the broker session needs a new login (broker.LoginNeeded).
const SessionExpired = "The broker session has expired or was refused: log in again with the broker helper's login command on the NAS, then reset the switch."

// brokerFailed halts trading for a broker call that failed, the same as halt
// does, but with halt.Switch.ThrowOnce: one broker problem, such as an
// expired session or a helper that is down, fails every call until it is
// fixed, and it halts and pushes once, not once per call. An expired session
// says so first in the evidence.
func (e *Executor) brokerFailed(ctx context.Context, evidence string, cause error) error {
	if broker.LoginNeeded(cause) {
		evidence = SessionExpired + " " + evidence
	}
	_, _, err := e.sw.ThrowOnce(ctx, halt.BrokerError, evidence)
	return errors.Join(fmt.Errorf("%w: %s", ErrHalted, evidence), cause, err)
}

// unknown moves a sent order whose outcome is not known to unknown, in its
// own transaction, and then halts trading.
func (e *Executor) unknown(ctx context.Context, o orders.Order, evidence string, cause error) error {
	ctx = context.WithoutCancel(ctx) // a cancelled run still records what happened
	if _, err := e.move(ctx, o, orders.Change{To: orders.Unknown, Actor: orders.Execution,
		Reason: "The broker's answer is not known; reconciliation looks it up. " + evidence}); err != nil {
		cause = errors.Join(cause, err)
	}
	return e.halt(ctx, halt.UnknownOrder, evidence, cause)
}

// describe names an order for evidence.
func describe(o orders.Order) string {
	return fmt.Sprintf("Order %d (%s %s %s shares of %s for %s)", o.ID, o.Strategy, o.Kind, o.Quantity, o.Symbol,
		clock.DateOf(o.Date).Format(clock.DateLayout))
}

// send moves an approved order to submitted, calls the broker exactly once,
// and records the answer.
func (e *Executor) send(ctx context.Context, o orders.Order, v risk.Verdict) (orders.Order, error) {
	extended := false
	if o.Scheduled() && o.Type != orders.Stop && !coins.IsSymbol(o.Symbol) {
		// Outside the regular session a limit order goes as an
		// extended-hours order.
		regular, err := e.calendar.InRegularSession(e.clock.Now())
		if err != nil {
			return orders.Order{}, fmt.Errorf("execution: %w", err)
		}
		extended = !regular
	}
	to, err := e.adapterFor(o)
	if err != nil {
		return orders.Order{}, err
	}
	o, err = e.move(ctx, o, orders.Change{To: orders.Submitted, Actor: orders.Execution,
		Reason: "Passed the risk check and sent to the broker.", Verdict: v.String()})
	if err != nil {
		return orders.Order{}, err
	}
	bo := broker.Order{Ref: o.Key, Symbol: o.Symbol, Side: broker.Side(o.Side), Type: broker.Type(o.Type),
		Quantity: o.Quantity, Price: o.Price, Session: o.Date, ExtendedHours: extended}
	rep, err := call(ctx, e.timeout, func(ctx context.Context) (broker.Report, error) { return broker.PlaceFor(ctx, to, bo) })
	switch {
	case err != nil:
		return orders.Order{}, e.unknown(ctx, o, describe(o)+" was sent, but the broker call failed: "+err.Error(), err)
	case rep.Ref != o.Key:
		return orders.Order{}, e.unknown(ctx, o, describe(o)+" was sent, but the broker answered about another order.", nil)
	}
	switch rep.Status {
	case broker.StatusAccepted:
		return e.move(ctx, o, orders.Change{To: orders.Accepted, Actor: orders.Broker, Reason: "The broker accepted it."})
	case broker.StatusFilled, broker.StatusPartiallyFilled:
		// Filled at once, as a marketable buy or a sell at the open can be:
		// the fill is recorded at the broker's price, with the holdings and
		// cash after it. A fill that cannot be recorded without a guess (no
		// price, more shares than ordered) leaves the order unknown.
		out, err := e.settleOne(ctx, o, rep, orders.Broker, "Filled when it was placed")
		var diff errDifference
		if errors.As(err, &diff) {
			return orders.Order{}, e.unknown(ctx, o, fmt.Sprintf("%s was sent and the broker answered %s, but the answer cannot be recorded: %s",
				describe(o), rep.Status, diff.what), nil)
		}
		if err != nil {
			return orders.Order{}, err
		}
		e.log.Info("order filled when placed", "order_key", out.Key, "symbol", out.Symbol, "state", string(out.State),
			"quantity", rep.Filled, "price", rep.FillPrice)
		return out, nil
	case broker.StatusRejected:
		why := "The broker refused it: " + orDefault(rep.Detail, "no reason given") + "."
		if _, err := e.move(ctx, o, orders.Change{To: orders.Rejected, Actor: orders.Broker, Reason: why}); err != nil {
			return orders.Order{}, err
		}
		return orders.Order{}, e.halt(ctx, halt.BrokerError, describe(o)+" was refused by the broker: "+
			orDefault(rep.Detail, "no reason given")+".", nil)
	default:
		return orders.Order{}, e.unknown(ctx, o, fmt.Sprintf("%s was sent, but the broker answered %q.",
			describe(o), rep.Status), nil)
	}
}

// cancel calls off one resting order at the broker, exactly once, and records
// the answer, with actor as the actor of the cancellation.
func (e *Executor) cancel(ctx context.Context, o orders.Order, actor orders.Actor, why string) (orders.Order, error) {
	to, err := e.adapterFor(o)
	if err != nil {
		return orders.Order{}, err
	}
	rep, err := call(ctx, e.timeout, func(ctx context.Context) (broker.Report, error) {
		return broker.CancelFor(ctx, to, o.Symbol, o.Key)
	})
	switch {
	case err != nil:
		return orders.Order{}, e.unknown(ctx, o, describe(o)+" was being called off, but the broker call failed: "+err.Error(), err)
	case rep.Ref != o.Key || rep.Status != broker.StatusCancelled:
		return orders.Order{}, e.unknown(ctx, o, fmt.Sprintf("%s was being called off, but the broker answered %q.",
			describe(o), rep.Status), nil)
	}
	return e.move(ctx, o, orders.Change{To: orders.Cancelled, Actor: actor, Reason: why})
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
