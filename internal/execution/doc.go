// Package execution is the execution layer: the one place orders are sent to
// the broker.
//
// It cannot be built without a risk check (New refuses a nil risk.Checker),
// and every order passes that check immediately before its own send, with
// the session's earlier sends counted, so the order count, cash and
// same-day rules see them.
//
// # The send window
//
// Send runs once a trading day, at 09:35 US Eastern, for that day's session,
// and refuses to run while the market is shut. It works the session's
// approved orders in a fixed order:
//
//  1. Ordinary sells (trims and rule exits), unless the stop switch is on.
//     Before each one goes, the selling strategy's resting stop on the
//     stock is resized to the shares its book will have left, or called off
//     when none will, so the stops and the sell never cover more shares than
//     are held. Other strategies' stops on the stock are not touched.
//  2. Protective stops, even while the switch is on. Each book holding a
//     stock (a strategy's, or the unassigned book's) keeps one resting stop
//     for exactly its shares, under its own strategy name. Its price is the
//     highest of the book's stop resting now, any protective sell proposed
//     for the session, and the stop the strategy's stop rules gave the
//     holding at the last close, so a trailing rule's raise after the close
//     is applied here and a stop never moves down. When the broker cancelled
//     or expired the book's last stop, that stop's price counts too, so its
//     replacement is never lower. A stop placed before the books existed
//     carries one strategy's name for every share; the unassigned book's
//     stop is never lower than it. When the price or the share count
//     changes, the old stop is called off and then the new one sent, never
//     the other way round, and books whose stops cover more than they own
//     are worked first, so a stock's stops never cover more shares than are
//     held.
//  3. Buys, unless the stop switch is on.
//
// An order the risk check refuses moves to `blocked` with the refusal as its
// reason and the verdict stored. An order the switch holds back stays
// `approved`; the end-of-day expiry calls it off.
//
// # Sending
//
// A send is two moves. The order moves to `submitted` and that is committed
// before the broker is called, so a crash mid-call leaves it `submitted` for
// reconciliation to look up. The broker is then called exactly once, under a
// time limit. An acceptance moves the order to `accepted`. An answer that
// the order filled at once, in full or in part, records the fill at the
// broker's price and moves the holdings and cash with it, as reconciliation
// does; a fill it cannot record without a guess (no price, more shares than
// ordered) moves the order to `unknown` and halts. A refusal moves it to
// `rejected` and halts trading. Any error, time-out or unclear answer
// moves it to `unknown` in its own transaction and then halts trading, and
// the run stops there: nothing is ever retried, and nothing more is sent
// until you reset the switch.
//
// A failed call to call off a resting stop does the same to that stop. An
// illegal state change halts trading through halt.Switch.OrderError.
//
// # The stop switch and reconciliation
//
// The same layer does what the stop switch asks of orders (StopBuys and
// CancelOpen, in stopswitch.go) and reconciles sherwood's records with the
// broker's (Reconcile, in reconcile.go). Every fill that a send or a lookup
// records also writes the holdings and cash after it, as a snapshot with
// source fills (holdings.Book), so in live mode the records follow the
// broker's fills and reconciliation compares like with like. Send, CancelOpen and Reconcile hold
// one lock, so they never run over each other. Every check reads the limits
// in force afresh: the strategy file's, tightened from the phone app
// (limits.Effective). While a stops_cancelled halt is active, Send places no
// protective stop.
package execution
