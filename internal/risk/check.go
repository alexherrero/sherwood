package risk

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/coins"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/money"
)

// Check runs the risk check on o against s. It reads nothing else and changes
// nothing, so the same inputs always give the same verdict.
func Check(o Order, s Snapshot) Verdict {
	if problems := details(o, s); len(problems) > 0 {
		return Verdict{Results: []Result{refuse(CheckDetails, strings.Join(problems, " "))}}
	}
	c := checker{o: o, s: s}
	c.value, c.valueErr = c.orderValue()

	var rs []Result
	switch o.Kind {
	case Buy:
		rs = []Result{
			c.stockShare(),
			c.orderValueLimit(),
			c.orderCount(),
			c.dailyLoss(),
			c.holdings(),
			c.sectorShare(),
			c.cash(),
			c.watchlist(),
			c.limitPrice(),
			c.sameDay(),
			c.notPaused(),
			c.switchAndBroker(),
			c.marketOpen(),
		}
	case Sell:
		rs = []Result{
			c.orderValueLimit(),
			c.orderCount(),
			c.dailyLoss(),
			c.sharesHeld(),
		}
		if !o.Price.IsZero() {
			rs = append(rs, c.limitPrice())
		}
		rs = append(rs,
			c.sameDay(),
			c.switchAndBroker(),
			c.marketOpen(),
		)
	case ProtectiveSell:
		rs = []Result{
			c.sharesHeld(),
			c.marketOpen(),
		}
	}
	for i, r := range rs {
		rs[i].Overridden = r.Limit && slices.Contains(o.Override, r.Check)
	}
	return Verdict{Results: rs}
}

// details lists what is missing or malformed in the order or the snapshot,
// so nothing below works on a value that was never set.
func details(o Order, s Snapshot) []string {
	var p []string
	if o.Symbol == "" {
		p = append(p, "The order names no stock.")
	}
	switch o.Kind {
	case Buy, Sell, ProtectiveSell:
	default:
		p = append(p, fmt.Sprintf("The order's kind (%s) is not a buy, a sell or a protective sell.", o.Kind))
	}
	switch {
	case o.Quantity.IsZero():
		p = append(p, "The order is for zero shares.")
	case coins.IsSymbol(o.Symbol):
		// A coin trades in fractions to its own increment, whatever the
		// fractional-shares setting says.
		if err := coins.Policy(o.Symbol, true).Check(o.Quantity); err != nil {
			p = append(p, fmt.Sprintf("The order is for %s of %s, finer than the coin's increment or for a coin not on the allowed list.", o.Quantity, o.Symbol))
		}
	default:
		if err := money.PolicyFor(s.Limits.FractionalShares).Check(o.Quantity); err != nil {
			p = append(p, fmt.Sprintf("The order is for %s shares, but fractional shares are off.", o.Quantity))
		}
	}
	switch {
	case o.Kind == Buy && o.Price.IsZero():
		p = append(p, "The buy has no limit price.")
	case o.Kind == ProtectiveSell && o.Price.IsZero() && coins.IsSymbol(o.Symbol):
		p = append(p, "The protective sell has no limit price.")
	case o.Kind == ProtectiveSell && o.Price.IsZero():
		p = append(p, "The protective sell has no stop price.")
	}
	// A protective sell runs no limit check of its own, and buys and
	// ordinary sells check the strategy's own limits, so a snapshot whose
	// top-level limits were never loaded is caught here.
	if !s.Limits.MaxOrderValue.IsPositive() {
		p = append(p, "The limits were not loaded: max_order_value is not set.")
	}
	if o.Session.IsZero() {
		p = append(p, "The order names no trading date.")
	}
	if s.Now.IsZero() {
		p = append(p, "The risk check was given no time.")
	}
	if s.Calendar == nil {
		p = append(p, "The risk check was given no exchange calendar.")
	}
	return p
}

// checker holds one check's inputs and the order's value.
type checker struct {
	o        Order
	s        Snapshot
	value    money.Money
	valueErr string
}

func pass(check, detail string) Result   { return Result{Check: check, Passed: true, Detail: detail} }
func refuse(check, detail string) Result { return Result{Check: check, Passed: false, Detail: detail} }

// over refuses an order that goes over a limit you set, which you may override.
func over(check, detail string) Result { return Result{Check: check, Detail: detail, Limit: true} }

// orderValue is shares times the limit or stop price, or times the last close
// for a sell at the open. The second result explains why it could not be found.
func (c checker) orderValue() (money.Money, string) {
	if c.o.Kind != Sell || !c.o.Price.IsZero() {
		return c.o.Price.Mul(c.o.Quantity), ""
	}
	closePrice, ok := c.close(c.o.Symbol)
	if !ok {
		return money.Money{}, fmt.Sprintf("There is no last close for %s to value the sell by.", c.o.Symbol)
	}
	return closePrice.Mul(c.o.Quantity), ""
}

// close returns a stock's last close, if there is a usable one.
func (c checker) close(symbol string) (money.Price, bool) {
	p, ok := c.s.LastCloses[symbol]
	return p, ok && !p.IsZero()
}

// held returns the shares held of a stock.
func (c checker) held(symbol string) money.Quantity { return c.s.Held[symbol] }

// bookSymbols lists the stocks a book holds, sorted, so any text built from
// them is the same on every run.
func bookSymbols(b Book) []string {
	var out []string
	for sym, q := range b.Held {
		if !q.IsZero() {
			out = append(out, sym)
		}
	}
	slices.Sort(out)
	return out
}

// bookValue is a book's cash plus its shares at their last closes. It
// refuses check when a held stock has no last close.
func (c checker) bookValue(check string, b Book) (money.Money, *Result) {
	total := b.Cash
	for _, sym := range bookSymbols(b) {
		p, ok := c.close(sym)
		if !ok {
			r := refuse(check, fmt.Sprintf("There is no last close for %s to value %s's book by.", sym, c.o.Strategy))
			return money.Money{}, &r
		}
		total = total.Add(p.Mul(b.Held[sym]))
	}
	return total, nil
}

// openBuys sums the session's open buys that match keep.
func (c checker) openBuys(keep func(DayOrder) bool) money.Money {
	var sum money.Money
	for _, d := range c.s.DayOrders {
		if d.Kind == Buy && d.Open && keep(d) {
			sum = sum.Add(d.Value)
		}
	}
	return sum
}

// book returns the order's strategy's book, or the refusal of check when the
// strategy has none.
func (c checker) book(check string) (Book, *Result) {
	b, ok := c.s.Books[c.o.Strategy]
	if !ok {
		r := refuse(check, fmt.Sprintf("The strategy file has no strategy %q, so its book and limits are not known.", c.o.Strategy))
		return Book{}, &r
	}
	return b, nil
}

// ownOpenBuys sums the session's open buys of the order's strategy that
// match keep and count against check.
func (c checker) ownOpenBuys(check string, keep func(symbol string) bool) money.Money {
	return c.openBuys(func(d DayOrder) bool { return d.Strategy == c.o.Strategy && !d.beyond(check) && keep(d.Symbol) })
}

// beyond reports whether d went over check's limit by your choice, so that it
// takes none of the room the limit leaves.
func (d DayOrder) beyond(check string) bool { return slices.Contains(d.Override, check) }

// stockShare: the largest share of the strategy's book one stock may hold
// after the buy fills. The book's value is its cash and its shares at their
// last closes, which the buy does not change. Applies to buys.
func (c checker) stockShare() Result {
	const name = CheckStockShare
	if c.valueErr != "" {
		return refuse(name, c.valueErr)
	}
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	limit, ok := ratio(b.Limits.MaxStockShare)
	if !ok {
		return refuse(name, fmt.Sprintf("%s's limit (max_stock_share) is not set.", c.o.Strategy))
	}
	total, r := c.bookValue(name, b)
	if r != nil {
		return *r
	}
	var held money.Money
	if q := b.Held[c.o.Symbol]; !q.IsZero() {
		p, _ := c.close(c.o.Symbol)
		held = p.Mul(q)
	}
	if !total.IsPositive() {
		return refuse(name, fmt.Sprintf("%s's book has no value yet, so the stock's share of it cannot be measured.", c.o.Strategy))
	}
	after := held.Add(c.ownOpenBuys(name, func(sym string) bool { return sym == c.o.Symbol })).Add(c.value)
	share := shareOf(after, total)
	if after.Cmp(times(total, limit)) > 0 {
		return over(name, fmt.Sprintf("After this buy %s would be %s of %s's book (%s of %s), over the %s limit.",
			c.o.Symbol, percent(share), c.o.Strategy, dollars(after), dollars(total), percent(limit)))
	}
	return pass(name, fmt.Sprintf("After this buy %s would be %s of %s's book; the limit is %s.",
		c.o.Symbol, percent(share), c.o.Strategy, percent(limit)))
}

// orderValueLimit: the largest value of a single order. Applies to buys and
// ordinary sells. Protective sells skip it, because a holding can grow past
// the limit and its stop must still cover every share.
func (c checker) orderValueLimit() Result {
	const name = CheckOrderValue
	if c.valueErr != "" {
		return refuse(name, c.valueErr)
	}
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	limit := b.Limits.MaxOrderValue
	if !limit.IsPositive() {
		return refuse(name, fmt.Sprintf("%s's limit (max_order_value) is not set.", c.o.Strategy))
	}
	if c.value.Cmp(limit) > 0 {
		return over(name, fmt.Sprintf("The order is worth %s, over the %s limit for one of %s's orders.", dollars(c.value), dollars(limit), c.o.Strategy))
	}
	return pass(name, fmt.Sprintf("The order is worth %s; the limit is %s.", dollars(c.value), dollars(limit)))
}

// orderCount: the most orders one strategy sends in one trading day.
// Protective sells neither count nor are blocked.
func (c checker) orderCount() Result {
	const name = CheckOrderCount
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	limit := b.Limits.MaxOrdersPerDay
	if limit < 1 {
		return refuse(name, fmt.Sprintf("%s's limit (max_orders_per_day) is not set.", c.o.Strategy))
	}
	n := 0
	for _, d := range c.s.DayOrders {
		if d.Kind != ProtectiveSell && d.Strategy == c.o.Strategy && !d.beyond(name) {
			n++
		}
	}
	if n+1 > limit {
		return over(name, fmt.Sprintf("For %s, %s already sent or approved today; the limit is %d a day.", c.o.Strategy, countOrders(n), limit))
	}
	return pass(name, fmt.Sprintf("This would be %s's order %d of at most %d today.", c.o.Strategy, n+1, limit))
}

// dailyLoss: when the strategy's shares have lost its limit over the last
// trading day, valued at the closes of the day before (PriorCloses) and the
// last closes, its trading stops for the session. Coins bought since the
// prior close are measured from what they cost (valueBefore). Only the
// strategy's own book counts. Applies to buys and ordinary sells; protective
// sells are not blocked.
func (c checker) dailyLoss() Result {
	const name = CheckDailyLoss
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	limit := b.Limits.DailyLossLimit
	if !limit.IsPositive() {
		return refuse(name, fmt.Sprintf("%s's limit (daily_loss_limit) is not set.", c.o.Strategy))
	}
	var before, after money.Money
	for _, sym := range bookSymbols(b) {
		last, ok := c.close(sym)
		prior, okPrior := c.s.PriorCloses[sym]
		if !ok || !okPrior || prior.IsZero() {
			return refuse(name, fmt.Sprintf("There are not two closes for %s to measure %s's loss over the last trading day by.", sym, c.o.Strategy))
		}
		before = before.Add(valueBefore(prior, b.Held[sym], b.Bought[sym]))
		after = after.Add(last.Mul(b.Held[sym]))
	}
	loss := before.Sub(after)
	if loss.Cmp(limit) >= 0 {
		return over(name, fmt.Sprintf("%s's shares lost %s over the last trading day, which reaches its %s daily loss limit, so its trading has stopped for this session.",
			c.o.Strategy, dollars(loss), dollars(limit)))
	}
	if !loss.IsPositive() {
		return pass(name, fmt.Sprintf("%s's shares did not lose money over the last trading day; its limit is %s.", c.o.Strategy, dollars(limit)))
	}
	return pass(name, fmt.Sprintf("%s's shares lost %s over the last trading day, under its %s limit.", c.o.Strategy, dollars(loss), dollars(limit)))
}

// valueBefore is what a holding was worth at the start of the measured day:
// the shares held then at the prior close, and those bought since at the
// price paid. Shares sold since are taken to be the oldest, so the ones left
// are the ones bought last.
func valueBefore(prior money.Price, held money.Quantity, bought []Lot) money.Money {
	var total money.Money
	for _, lot := range slices.Backward(bought) {
		older, err := held.Sub(lot.Quantity)
		if err != nil { // fewer are left than were bought here
			return total.Add(lot.Price.Mul(held))
		}
		total, held = total.Add(lot.Price.Mul(lot.Quantity)), older
	}
	return total.Add(prior.Mul(held))
}

// holdings: at most the strategy's limit (and never more than
// config.MaxHoldings) of stocks in its book after the buy fills. Applies to
// buys.
func (c checker) holdings() Result {
	const name = CheckHoldings
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	limit := min(b.Limits.MaxHoldings, config.MaxHoldings)
	if limit < 1 {
		return refuse(name, fmt.Sprintf("%s's limit (max_holdings) is not set.", c.o.Strategy))
	}
	stocks, beyond := make(map[string]bool), make(map[string]bool)
	for sym, q := range b.Held {
		if !q.IsZero() {
			stocks[sym] = true
		}
	}
	for _, d := range c.s.DayOrders {
		if d.Kind == Buy && d.Open && d.Strategy == c.o.Strategy {
			if d.beyond(name) {
				beyond[d.Symbol] = true
			} else {
				stocks[d.Symbol] = true
			}
		}
	}
	stocks[c.o.Symbol] = true
	n := len(stocks)
	all := n
	for sym := range beyond {
		if !stocks[sym] {
			all++
		}
	}
	// Sherwood's own ceiling counts every buy, and is not yours to go over.
	if all > config.MaxHoldings {
		return refuse(name, fmt.Sprintf("After this buy %s's book would have %d holdings, over the limit of %d that sherwood allows.", c.o.Strategy, all, config.MaxHoldings))
	}
	if n > limit {
		return over(name, fmt.Sprintf("After this buy %s's book would have %d holdings, over the limit of %d.", c.o.Strategy, n, limit))
	}
	return pass(name, fmt.Sprintf("After this buy %s's book would have %d holdings; the limit is %d.", c.o.Strategy, n, limit))
}

// sectorShare: the largest share of the strategy's book in one sector,
// when the strategy's limit is set. The book's value is its cash and its
// shares at their last closes; its own open buys count. Applies to buys.
func (c checker) sectorShare() Result {
	const name = CheckSectorShare
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	if b.Limits.MaxSectorShare == nil {
		return pass(name, fmt.Sprintf("%s has no sector limit.", c.o.Strategy))
	}
	if c.valueErr != "" {
		return refuse(name, c.valueErr)
	}
	limit, ok := ratio(*b.Limits.MaxSectorShare)
	if !ok {
		return refuse(name, fmt.Sprintf("%s's limit (max_sector_share) is not a number.", c.o.Strategy))
	}
	sector := c.s.Sectors[c.o.Symbol]
	if sector == "" {
		return refuse(name, fmt.Sprintf("The strategy file gives no sector for %s.", c.o.Symbol))
	}
	total, res := c.bookValue(name, b)
	if res != nil {
		return *res
	}
	if !total.IsPositive() {
		return refuse(name, fmt.Sprintf("%s's book has no value yet, so the sector's share of it cannot be measured.", c.o.Strategy))
	}
	inSector := func(sym string) bool { return c.s.Sectors[sym] == sector }
	var after money.Money
	for _, sym := range bookSymbols(b) {
		if inSector(sym) {
			p, _ := c.close(sym)
			after = after.Add(p.Mul(b.Held[sym]))
		}
	}
	after = after.Add(c.ownOpenBuys(name, inSector)).Add(c.value)
	share := shareOf(after, total)
	if after.Cmp(times(total, limit)) > 0 {
		return over(name, fmt.Sprintf("After this buy the %s sector would be %s of %s's book (%s of %s), over the %s limit.",
			sector, percent(share), c.o.Strategy, dollars(after), dollars(total), percent(limit)))
	}
	return pass(name, fmt.Sprintf("After this buy the %s sector would be %s of %s's book; the limit is %s.",
		sector, percent(share), c.o.Strategy, percent(limit)))
}

// cash: a buy may not cost more than the cash not already promised to the
// session's other buys, in the account or in its strategy's book. No margin.
// Applies to buys.
func (c checker) cash() Result {
	const name = CheckCash
	free := c.s.Cash.Sub(c.openBuys(func(DayOrder) bool { return true }))
	if c.value.Cmp(free) > 0 {
		return refuse(name, fmt.Sprintf("The buy costs %s, more than the %s of cash free after today's other buys. Sherwood never borrows to buy.",
			dollars(c.value), dollars(free)))
	}
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	own := b.Cash.Sub(c.openBuys(func(d DayOrder) bool { return d.Strategy == c.o.Strategy }))
	if c.value.Cmp(own) > 0 {
		return refuse(name, fmt.Sprintf("The buy costs %s, more than the %s of cash free in %s's book after its other buys today. A strategy buys only with its own cash.",
			dollars(c.value), dollars(own), c.o.Strategy))
	}
	return pass(name, fmt.Sprintf("The buy costs %s; %s of cash is free after today's other buys, and %s's book has %s of cash free after its own.",
		dollars(c.value), dollars(free), c.o.Strategy, dollars(own)))
}

// watchlist: the stock is on the strategy's own list, on the watchlist or
// already held. Another strategy's list does not count. A coin can only be
// on a strategy's own list: the watchlist holds stocks only. Applies to
// buys.
func (c checker) watchlist() Result {
	const name = CheckWatchlist
	switch {
	case !c.held(c.o.Symbol).IsZero():
		return pass(name, fmt.Sprintf("%s is already held.", c.o.Symbol))
	case slices.Contains(c.s.Watchlist, c.o.Symbol):
		return pass(name, fmt.Sprintf("%s is on the watchlist.", c.o.Symbol))
	case slices.Contains(c.s.Books[c.o.Strategy].Stocks, c.o.Symbol):
		return pass(name, fmt.Sprintf("%s is on %s's own list.", c.o.Symbol, c.o.Strategy))
	default:
		return over(name, fmt.Sprintf("%s is not on %s's own list or the watchlist, and is not held.", c.o.Symbol, c.o.Strategy))
	}
}

// limitPrice: the limit price is within the configured distance of the last
// close, which for an order made at a scheduled run is that run's checked
// price. Applies to buys and limit sells.
func (c checker) limitPrice() Result {
	const name = CheckLimitPrice
	limit, ok := ratio(c.s.Limits.MaxLimitDistance)
	if !ok {
		return refuse(name, "The limit (max_limit_distance) is not set.")
	}
	closePrice, ok := c.close(c.o.Symbol)
	if !ok {
		return refuse(name, fmt.Sprintf("There is no last close for %s to measure the limit price against.", c.o.Symbol))
	}
	gap := c.o.Price.Decimal().Sub(closePrice.Decimal()).Abs()
	distance := gap.DivRound(closePrice.Decimal(), 6)
	if gap.Cmp(closePrice.Decimal().Mul(limit)) > 0 {
		return over(name, fmt.Sprintf("The limit price %s is %s from the last close of %s, further than the %s allowed.",
			c.o.Price.Money().String(), percent(distance), closePrice.String(), percent(limit)))
	}
	return pass(name, fmt.Sprintf("The limit price %s is %s from the last close of %s; at most %s is allowed.",
		c.o.Price.Money().String(), percent(distance), closePrice.String(), percent(limit)))
}

// sharesHeld: a sell is of shares held, at no more than the shares held.
// Applies to every sell, protective or not.
func (c checker) sharesHeld() Result {
	const name = CheckSharesHeld
	held := c.held(c.o.Symbol)
	if held.IsZero() {
		return refuse(name, fmt.Sprintf("%s is not held, and sherwood never sells short.", c.o.Symbol))
	}
	if c.o.Quantity.Cmp(held) > 0 {
		return refuse(name, fmt.Sprintf("The order sells %s, but the holding is only %s.", shares(c.o.Quantity), shares(held)))
	}
	return pass(name, fmt.Sprintf("The order sells %s of the %s held.", shares(c.o.Quantity), shares(held)))
}

// sameDay: no buying and selling the same stock on the same day. Applies to
// buys and ordinary sells. A coin may be traded both ways: the rule keeps
// clear of the pattern-day-trader rule, which covers stocks only, and a coin
// held overnight is sold in the morning and bought again that afternoon. But
// a coin its stop has sold today is not bought back today: with the shares
// gone, the daily loss limit no longer sees that loss.
func (c checker) sameDay() Result {
	const name = CheckSameDay
	coin := coins.IsSymbol(c.o.Symbol)
	for _, d := range c.s.DayOrders {
		if coin && d.Kind != ProtectiveSell {
			continue
		}
		if d.Symbol == c.o.Symbol && d.Kind.IsSell() != c.o.Kind.IsSell() {
			return refuse(name, fmt.Sprintf("%s already has a %s today, so this %s would trade it both ways in one day.",
				c.o.Symbol, d.Kind, c.o.Kind))
		}
	}
	if coin {
		return pass(name, fmt.Sprintf("%s is a coin, so it may be bought and sold in one day.", c.o.Symbol))
	}
	return pass(name, fmt.Sprintf("%s has no opposite order today.", c.o.Symbol))
}

// notPaused: the strategy is not paused after its book fell past its
// max_loss_from_peak. Applies to buys; a paused strategy may still sell.
func (c checker) notPaused() Result {
	const name = CheckPaused
	b, r := c.book(name)
	if r != nil {
		return *r
	}
	if b.Paused != "" {
		return over(name, b.Paused)
	}
	return pass(name, fmt.Sprintf("%s is not paused.", c.o.Strategy))
}

// switchAndBroker: the stop switch is off and the broker is healthy. Protective
// sells are not blocked.
func (c checker) switchAndBroker() Result {
	const name = CheckSwitch
	switch {
	case !c.s.SwitchOff:
		return refuse(name, "The stop switch is on, so only protective sells go through until you reset it.")
	case !c.s.BrokerHealthy:
		return refuse(name, "The broker is not answering, so only protective sells go through.")
	default:
		return pass(name, "The stop switch is off and the broker is answering.")
	}
}

// marketOpen: the market is open for the order's session, or the order is a
// resting stop. At preview the session only has to be still ahead. An order
// sent at a scheduled run reads the market hours table instead: the market
// must be open, extended hours included, at the moment it is sent.
func (c checker) marketOpen() Result {
	const name = CheckMarketOpen
	if coins.IsSymbol(c.o.Symbol) {
		// A coin trades around the clock, every day.
		return pass(name, "The crypto market is always open.")
	}
	if c.o.Kind == ProtectiveSell {
		return pass(name, "A protective sell rests at the broker as a stop order, so it may be placed at any hour.")
	}
	if c.o.SendAt != nil {
		return c.runOpen()
	}
	date := c.o.Session.In(clock.Eastern).Format(clock.DateLayout)
	sess, err := c.s.Calendar.Session(c.o.Session)
	switch {
	case errors.Is(err, clock.ErrClosed):
		return refuse(name, fmt.Sprintf("The order is for %s, when the exchange is closed.", date))
	case errors.Is(err, clock.ErrNotCovered):
		return refuse(name, fmt.Sprintf("The order is for %s, outside the exchange calendar, so sherwood cannot tell whether the market is open.", date))
	case err != nil:
		return refuse(name, fmt.Sprintf("The session for %s could not be read: %v.", date, err))
	}
	closes := sess.Close.Format("3:04 PM") + " ET"
	if !c.s.Now.Before(sess.Close) {
		return refuse(name, fmt.Sprintf("The order was for the %s session, which closed at %s.", date, closes))
	}
	if c.s.Preview {
		return pass(name, fmt.Sprintf("The order is for the %s session, which has not closed yet; this is checked again when it is sent.", date))
	}
	if c.s.Now.Before(sess.Open) {
		return refuse(name, fmt.Sprintf("The market opens at %s ET on %s; it is not open yet.", sess.Open.Format("3:04 PM"), date))
	}
	return pass(name, fmt.Sprintf("The market is open until %s.", closes))
}

// runOpen is marketOpen for a stock's order sent at a scheduled run; a
// coin's is passed by marketOpen, the crypto market being always open.
func (c checker) runOpen() Result {
	const name = CheckMarketOpen
	send := c.o.SendAt.In(clock.Eastern).Format("2006-01-02 15:04") + " ET"
	if c.s.Preview {
		if !c.s.Now.Before(*c.o.SendAt) {
			return refuse(name, fmt.Sprintf("The order was to go out at its strategy's run at %s, which has passed.", send))
		}
		return pass(name, fmt.Sprintf("The order goes out at its strategy's run at %s; the market hours are checked again then.", send))
	}
	open, why, err := c.s.Calendar.IsOpen(clock.Stocks, c.s.Now)
	switch {
	case errors.Is(err, clock.ErrNotCovered):
		return refuse(name, "The run is outside the exchange calendar, so sherwood cannot tell whether the market is open.")
	case err != nil:
		return refuse(name, fmt.Sprintf("The market hours could not be read: %v.", err))
	case !open:
		return refuse(name, fmt.Sprintf("The market is closed at %s: %s.", c.s.Now.In(clock.Eastern).Format("15:04")+" ET", strings.TrimSuffix(why, ".")))
	}
	regular, err := c.s.Calendar.InRegularSession(c.s.Now)
	if err != nil {
		return refuse(name, fmt.Sprintf("The market hours could not be read: %v.", err))
	}
	if regular {
		return pass(name, "The market is open: the regular session.")
	}
	return pass(name, "The market is open: extended hours, which take limit orders only.")
}

// ratio reads a share from the strategy file exactly. It is false when the
// share is unset or not above zero.
func ratio(d config.Decimal) (decimal.Decimal, bool) {
	r, err := decimal.NewFromString(d.String())
	if err != nil || !r.IsPositive() {
		return decimal.Decimal{}, false
	}
	return r, true
}

// times is m times a ratio, exactly.
func times(m money.Money, r decimal.Decimal) money.Money {
	return money.FromDecimal(m.Decimal().Mul(r))
}

// shareOf is part over whole, to six places, for display only; the limits
// are compared by multiplying, never by this rounded figure.
func shareOf(part, whole money.Money) decimal.Decimal {
	return part.Decimal().DivRound(whole.Decimal(), 6)
}

var hundred = decimal.NewFromInt(100)

// percent writes a share as a percentage to at most one place: 0.10 is 10%.
func percent(r decimal.Decimal) string {
	return r.Mul(hundred).Round(1).String() + "%"
}

// dollars writes an amount rounded to the cent: $1,234.50 is written $1234.50.
func dollars(m money.Money) string {
	r := m.RoundCents()
	if r.IsNegative() {
		return "-$" + r.Neg().String()
	}
	return "$" + r.String()
}

// shares writes a share count with its noun.
func shares(q money.Quantity) string {
	if q.Equal(money.MustParseQuantity("1")) {
		return "1 share"
	}
	return q.String() + " shares"
}

// countOrders writes a count of orders with its noun.
func countOrders(n int) string {
	if n == 1 {
		return "1 order was"
	}
	return fmt.Sprintf("%d orders were", n)
}
