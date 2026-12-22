# Plan: Home opens on your money (v2.11.0)

Status: done
Started: 2026-12-20

## Goal

Home opens on the account's value and one chart of every book, with the service status reduced to what needs you. Orders and strategy settings sit one or two taps away. Design input from agy (Gemini), rulings from the operator (2026-12-20): Home as agy proposed; the chart in % change; all four extras.

## Tasks

1. [x] Home: balance hero (total with cash, gain, today), one multi-line chart (an Account line, the sum of every book, plus one line per strategy, % change from the range's start, ranges 1W/1M/3M/1Y/All), strategy cards (value, range change, holdings and cash), a quiet status line, alerts only when they matter (halt, live gate, failed after-close, orders waiting). Stop switch stays reachable from the header.
2. [x] Navigation: Portfolio tab and page renamed Holdings; /strategies redirects to Home keeping ?range; strategy pages belong to the Home tab with a back link to Home.
3. [x] Orders: a "Buy or sell" jump link at the top of a strategy's page; Buy and Sell links per strategy on a stock's page, prefilling the hand order form; a list of strategies to order by hand on Approve, under Propose now.
4. [x] Strategy settings on the strategy's page: tighten a limit and resume a pause there, with the result shown there; Settings keeps a summary with links.
5. [x] Tests, lint, adversarial review, docs (design amendment, how-to updates), PR, CI, release on the operator's go.

## What shipped

Home (today.go, home.html) leads with the account value (portfolioIn's total with cash, gain, today's change), then compare.go's compareIn: one drawLines chart with an Account line (totalSeries: each book's newest value on or before each date, carried over dates it has none, no total on a date whose newest record for any book was skipped) and a line per strategy, in percent from the range's start, ranges 1W/1M/3M/1Y/All (default 3M); strategy rows with value, range change, holdings and cash. Status is one line to Activity's jobs; a failed after-close run and waiting orders show as alerts only when they happen; the paper banner went (the header pill says it); the stop switch stays at the bottom, at the top while on. /strategies redirects to Home keeping ?range; strategy pages sit under the Home tab with a back link to Home; the Portfolio tab and page are Holdings. A stock's page links each holding strategy to its hand order form (prefilled via ?symbol&side) on approval devices; a strategy's page leads with Buy or sell, and takes its own tighten and resume, redirecting back with the result at #result; Settings lists strategies as links; Approvals lists strategies to order for by hand. The adversarial review found two defects, both fixed with tests: unescaped strategy names in links, and a same-date valued-then-skipped book counting in the total. Rendered and checked at phone size; chart labels widened to 340 units for ~16-character names.

## Verification

- go test ./... and golangci-lint v2.15.0 clean.
- The Account line sums every book, carries a book's last value over dates it has none (crypto weekends), and stops on a date where any book's newest record was skipped.
- No hand-order link shows off an approval device, for a scheduled strategy, or for a coin.
- The stop switch is on Home and reachable from the header link in every state.

## Locked design calls

- % change, not dollars: the $10k account and $2.5k books compare fairly; dollars show on the cards.
- Home takes over the Strategies page; per-strategy detail (worst drop, win rate, trades) stays on each strategy's page.
- The off-state stop switch stays an open card at the bottom of Home (no collapsed details): one tap from the header link, no script needed.
- Holdings keeps its summary card: it is the page for the stock lists, and the balance there costs nothing.
- The live banner stays in live mode; the paper banner goes (the header's PAPER pill says it).
