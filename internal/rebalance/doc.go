// Package rebalance moves money between the strategies, back to the shares
// that their capital in the strategy file gives them, when you ask for it
// ("sherwood rebalance"). Nothing rebalances on its own.
//
// Each strategy keeps its own book throughout. A strategy worth more than its
// share gives its free cash first, and sells part of each stock it holds only
// for the rest; one worth less takes what the others give. The amounts and the
// shares to sell are fixed when you say yes (Start).
//
// Free cash moves at once. Selling takes longer, because its orders go the
// usual way: proposed at the evening run, checked against the limits, and
// approved by you or by your standing approval. So each evening run carries an
// open rebalance on (Continue): cash the sells have brought in moves, and what
// is left to sell is proposed again. Once the money has moved, a strategy that
// buys and holds tops up what it owns, which its rule never does by itself;
// any other strategy uses the cash at its next signals.
//
// A rebalance ends when that is done, when its time runs out (SellDays,
// TopUpDays), when the trading mode or the strategies change under it, or when
// you stop it.
package rebalance
