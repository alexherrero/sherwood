package risk

import (
	"fmt"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// Kind is what an order does. The zero value is deliberately invalid.
type Kind int

// The three kinds of order the risk check knows.
const (
	// Buy is a day limit buy, of a new stock or more of one already held.
	Buy Kind = iota + 1
	// Sell is an ordinary sell sent at the open: a trim or a rule's exit. It
	// waits for approval like a buy.
	Sell
	// ProtectiveSell is a stop-loss or trailing-stop sell, resting at the
	// broker as a standing stop order. It skips approval and passes the
	// shorter list.
	ProtectiveSell
)

// String names the kind in plain words.
func (k Kind) String() string {
	switch k {
	case Buy:
		return "buy"
	case Sell:
		return "sell"
	case ProtectiveSell:
		return "protective sell"
	default:
		return fmt.Sprintf("Kind(%d)", int(k))
	}
}

// IsSell reports whether k sells shares.
func (k Kind) IsSell() bool { return k == Sell || k == ProtectiveSell }

// Order is the order being checked.
type Order struct {
	// Strategy names the strategy that made the order. A buy or an ordinary
	// sell is checked against that strategy's book and limits
	// (Snapshot.Books).
	Strategy string
	Symbol   string
	Kind     Kind
	Quantity money.Quantity
	// Price is a buy's limit price or a protective sell's stop price. An
	// ordinary sell goes at the open and is valued at the stock's last
	// close, so it leaves Price zero; one sent at a scheduled run is a limit
	// sell, and Price is its limit.
	Price money.Price
	// Session is the trading date the order is for: any time on that
	// Eastern date.
	Session time.Time
	// SendAt is the scheduled run the order goes out at, or nil for an
	// order sent at 09:35 ET. A scheduled order's market-open rule reads the
	// market hours table at the moment it is sent, extended hours included.
	SendAt *time.Time
	// Override names the checks whose limits you chose to go over for this
	// order. Only a limit of yours can be gone over; see Result.Limit.
	Override []string
}

// DayOrder is one of the session's other orders that count against today's
// limits.
//
// Pass every order for the session that has traded or may still trade:
// approved, submitted, accepted, partly or wholly filled, or unknown. Leave
// out declined, blocked and rejected orders, orders called off or expired that
// filled nothing, and the order being checked itself. A resting protective
// stop counts only once it has filled, wholly or partly, in the session.
type DayOrder struct {
	// Strategy names the strategy that made the order.
	Strategy string
	Symbol   string
	Kind     Kind
	// Value is the order's value: shares times the limit or stop price, or
	// times the last close for an ordinary sell.
	Value money.Money
	// Open is true for a buy whose cash is promised but not yet out of
	// Snapshot.Cash: approved or sent, and not yet settled.
	Open bool
	// Override is the order's own Order.Override. It goes on top of those
	// limits, so they don't count it against the day's other orders. Its cash
	// always counts.
	Override []string
}

// Snapshot is everything the check reads besides the order.
type Snapshot struct {
	// Now is the time of the check, from the injected clock.
	Now time.Time
	// Calendar is the exchange calendar.
	Calendar *clock.Calendar
	// Preview is true when the check runs at proposal or on the approval
	// card rather than just before sending. A previewed order passes the
	// market check if its session has not closed yet; at send the market
	// must be open. The zero value is the stricter send check.
	Preview bool

	// Limits are the effective top-level limits: the strategy file's,
	// tightened by any tightening recorded from the app. Each strategy's own
	// limits are in Books.
	Limits config.Limits
	// Sectors gives each stock's sector, from the strategy file. It is read
	// only for a strategy whose sector limit is set.
	Sectors map[string]string
	// Watchlist is the watchlist in force: the strategy file's, plus the
	// stocks added from the phone app (limits.Watchlist). A strategy may
	// also buy what its own list names; see Book.Stocks.
	Watchlist []string

	// Held is the shares held of each stock. A stock with zero shares, or
	// none listed, is not held.
	Held map[string]money.Quantity
	// Cash is the cash on hand, before the session's open buys settle.
	Cash money.Money
	// Books are each strategy's book and limits, by strategy name (see
	// NewBooks). A buy or an ordinary sell whose strategy has no book here is
	// refused.
	Books map[string]Book
	// LastCloses is each stock's last checked close.
	LastCloses map[string]money.Price
	// PriorCloses is each stock's checked close on the trading day before
	// LastCloses' day. A strategy's daily loss is its shares' fall from
	// these closes to LastCloses; see Book.Bought for coins bought since.
	PriorCloses map[string]money.Price
	// DayOrders are the session's other orders; see DayOrder.
	DayOrders []DayOrder

	// SwitchOff is true when the stop switch is off: no halt is active.
	SwitchOff bool
	// BrokerHealthy is true when the broker adapter is answering.
	BrokerHealthy bool
}

// Book is one strategy's book and limits, as the risk check reads them.
type Book struct {
	// Limits are the strategy's limits in force.
	Limits config.StrategyLimits
	// Stocks are the stocks and coins the strategy file lists for the
	// strategy: it may buy these whether or not they are on the watchlist.
	Stocks []string
	// Held is the shares the book holds of each stock.
	Held map[string]money.Quantity
	// Bought is the book's buys of each coin after the coin's close in
	// Snapshot.PriorCloses, oldest first. The daily loss measures those coins
	// from the price paid, not from a close they were not held at.
	Bought map[string][]Lot
	// Cash is the book's cash, before its open buys settle.
	Cash money.Money
	// Paused is why the strategy is paused, or "" when it is not. A paused
	// strategy's buys are refused; its sells are not.
	Paused string
}

// Lot is a quantity bought at one price.
type Lot struct {
	Quantity money.Quantity
	Price    money.Price
}

// NewBooks builds Snapshot.Books from the strategy file, for each strategy's
// own stocks, each strategy's limits in force (limits.StrategiesInForce),
// each book's shares and cash, the coins it has bought since the prior close
// (orders.CoinsBought), and each paused strategy's reason, by strategy name.
// A strategy with nothing recorded yet gets an empty book.
func NewBooks(file *config.Strategy, lims map[string]config.StrategyLimits, held map[string]map[string]money.Quantity,
	cash map[string]money.Money, bought map[string]map[string][]Lot, paused map[string]string) map[string]Book {
	stocks := make(map[string][]string, len(file.Strategies))
	for _, def := range file.Strategies {
		stocks[def.Name] = def.Stocks
	}
	out := make(map[string]Book, len(lims))
	for name, l := range lims {
		out[name] = Book{Limits: l, Stocks: stocks[name], Held: held[name], Bought: bought[name], Cash: cash[name],
			Paused: paused[name]}
	}
	return out
}

// Checker is the risk check as the execution layer holds it.
type Checker interface {
	Check(Order, Snapshot) Verdict
}

// Standard is the real risk check, Check.
type Standard struct{}

// Check runs the real risk check.
func (Standard) Check(o Order, s Snapshot) Verdict { return Check(o, s) }

// The checks, by the names a verdict shows.
const (
	CheckDetails     = "Order details"
	CheckStockShare  = "One stock's share of the strategy's book"
	CheckOrderValue  = "Value of one order"
	CheckOrderCount  = "Orders in one day"
	CheckDailyLoss   = "Daily loss limit"
	CheckHoldings    = "Number of holdings"
	CheckSectorShare = "One sector's share of the strategy's book"
	CheckCash        = "Cash only"
	CheckWatchlist   = "On the strategy's list, the watchlist or held"
	CheckLimitPrice  = "Limit price near the last close"
	CheckSharesHeld  = "Shares held"
	CheckSameDay     = "No buy and sell of one stock in one day"
	CheckPaused      = "Strategy not paused"
	CheckSwitch      = "Stop switch off and broker healthy"
	CheckMarketOpen  = "Market open"
)

// Result is one check's outcome.
type Result struct {
	// Check is the check's name, one of the Check constants.
	Check string
	// Passed reports whether the order passed this check.
	Passed bool
	// Detail says in plain words why it passed or was refused.
	Detail string
	// Limit is true on a refusal by a limit you set, measured and gone over.
	// You may override that. A refusal without it is a fact, such as the cash
	// or the shares held, or a limit that could not be measured, and stands.
	Limit bool
	// Overridden is true when Order.Override lets a refusal by a limit go.
	Overridden bool
}

// Verdict is the risk check's answer: every check that applies to the order,
// in a fixed order.
type Verdict struct {
	Results []Result
}

// Passed reports whether the order may go: at least one check ran and every
// check passed.
func (v Verdict) Passed() bool {
	if len(v.Results) == 0 {
		return false
	}
	for _, r := range v.Results {
		if !r.Passed && !r.Overridden {
			return false
		}
	}
	return true
}

// Refusals returns the checks that refused the order, but not those you
// overrode.
func (v Verdict) Refusals() []Result {
	var out []Result
	for _, r := range v.Results {
		if !r.Passed && !r.Overridden {
			out = append(out, r)
		}
	}
	return out
}

// Overridable reports whether limits you set are all that refuses the order.
func (v Verdict) Overridable() bool {
	ref := v.Refusals()
	for _, r := range ref {
		if !r.Limit {
			return false
		}
	}
	return len(ref) > 0
}

// Reason gives the refusal reasons in one line, for a blocked order's stored
// reason. It is empty when the order passed.
func (v Verdict) Reason() string {
	if len(v.Results) == 0 {
		return "The risk check ran no checks."
	}
	var parts []string
	for _, r := range v.Refusals() {
		parts = append(parts, r.Check+": "+r.Detail)
	}
	return strings.Join(parts, " ")
}

// String lists every check on its own line, passed, overridden or refused, for the
// approval card and the order's stored verdict.
func (v Verdict) String() string {
	if len(v.Results) == 0 {
		return "Refused: the risk check ran no checks."
	}
	var b strings.Builder
	for i, r := range v.Results {
		if i > 0 {
			b.WriteByte('\n')
		}
		switch {
		case r.Passed:
			b.WriteString("Passed: ")
		case r.Overridden:
			b.WriteString("Overridden: ")
		default:
			b.WriteString("Refused: ")
		}
		b.WriteString(r.Check)
		b.WriteString(". ")
		b.WriteString(r.Detail)
	}
	return b.String()
}
