# Rule library and back-test reference

Every trade sherwood suggests comes from a rule in its rule library. A strategy in `strategy.yaml` picks rules from the library by name and gives each one its settings; sherwood then runs those rules after each market close and turns what they say into signals. This page lists every rule type, every setting it takes and the values each setting accepts, explains how one strategy's rules are combined into a single answer per stock, and describes the commands that check and back-test a strategy file.

Every example on this page uses made-up symbols and placeholder numbers to show the shape of the file. None of it is a recommendation, and nothing here is financial advice. A rule is a mechanical test of past prices, not a judgement about a company.

## Writing a rule

Each entry under a strategy's `rules` is one rule type and its settings:

```yaml
strategies:
  - name: example-trend
    capital: "4000.00"
    stocks: [TECH1, TECH2, HLTH1]
    rules:
      - type: moving_average_cross
        settings:
          fast_days: 20
          slow_days: 50
      - type: trailing_stop
        settings:
          distance: 0.10
      - type: size_by_risk
        settings:
          risk_per_trade: 0.01
```

**Every setting is required.** A rule type has no defaults of its own, so nothing is ever set by accident. A missing setting, a setting the rule type does not take and a value out of range are all refused when sherwood starts, and the error names the strategy, the rule's position and the setting:

```text
refusing to start: strategy file is invalid: strategy "example-trend": rules[0] (moving_average_cross): slow_days is missing; it must be a whole number from 3 to 300
```

The [settings and strategy file reference](settings-and-strategy-files#rules) covers the rest of a strategy: its name, its capital and its stocks.

### Kinds of setting value

| Kind | Written as | Accepted |
|---|---|---|
| Whole number | Digits only, such as `20` | Within the range the setting gives. No sign, decimal point or exponent. |
| Fraction | A plain decimal such as `0.05`, which means 5% | Above 0 and below 1. `.05`, `5e-2`, `5%` and a sign are refused. |
| Dollar amount | A plain decimal such as `"250.00"` | Above 0, with at most two decimal places. |
| Number | A plain decimal such as `25` or `1.5` | Above 0 and at most 1000. Used for ratios that can pass 1, such as price to earnings. |

Like the limits, these are read from the exact text you wrote and never pass through a floating-point number, so `0.05` stays exactly `0.05`.

### The five kinds of rule

- **Signal rules** look at one stock's prices and say buy, add, sell or no change. A buy is for a stock the strategy does not hold, and an add is for one it does.
- **The ranking rule** looks at all of a strategy's stocks together, because a rank only means something among the others. It can also say trim.
- **Stop rules** work out a holding's stop price, and say sell when the stock has closed at or below it. They run only for stocks the strategy holds.
- **Sizing rules** decide how many shares a buy is for. They never decide whether to buy.
- **Filter rules** read a stock's dividends and SEC figures and let a buy or add through only when the stock passes. They never buy or sell on their own. See [Research data the filters read](#research-data-the-filters-read).

A working strategy usually has at least one signal or ranking rule to say when to buy, one stop rule to protect what it holds, and exactly one sizing rule. A strategy with no sizing rule never buys. `trend_blend` is the exception: it stands alone and sizes its own orders.

### When a rule speaks

Signal and ranking rules, apart from `buy_and_hold` and `trend_blend`, signal on the day their condition **starts** to hold, not on every day it goes on holding. A run of new highs is one breakout, and a cross is one cross, so a buy you decline on your phone is not proposed again the next day.

Stop rules are different: a stop is a level. A holding that has closed at or below its stop gets a sell on every day it is still held.

A rule needs enough history to answer. When it has too few days of prices it says no change, with a reason such as `needs 51 days of prices and has 40`. The longest look-back any setting allows is 300 trading days, and a rule can need up to 302 days of prices.

### How a strategy's rules combine

Each stock gets one answer a day from all of its strategy's rules together. The first of these that any rule gives wins:

1. A stop rule's sell.
2. Any other rule's sell.
3. A trim.
4. A buy or add.
5. No change.

Then every filter rule looks at a buy or add. If the stock fails any filter, the answer becomes no change, with that filter's reason, such as `min_dividend_yield: yields 1.2%, below 2%`. A held stock that fails gets a hold suggestion that says so, such as `min_dividend_yield: no longer passes: yields 1.2%, below 2%`; sherwood does not sell it for that. Filters never hold back a sell, a trim or a stop.

So a stop always comes first, any sell beats a buy, and a trim beats a buy. The reason recorded with the signal is that of the first rule, in the order the rules are written in the file, that gave the winning answer. It is written as the rule type and the rule's own reason, such as `breakout: closed at 10.50, above its 50-day high of 10.00`. When a strategy has more than one stop rule, a holding's stop is the highest of them.

The daily run and the back-tester both use this same combining code, so a back-test and a live day decide alike.

### Checks across a strategy's rules

Besides each setting's own range, sherwood checks these within each strategy when it starts:

- At most one sizing rule.
- `size_by_risk` needs a `fixed_stop` or a `trailing_stop` in the same strategy, because it sizes from the distance to the stop.
- `moving_average_cross`'s `slow_days` must be more than its `fast_days`.
- `momentum_ranking`'s `exit_rank` must be at least its `top`, and its `top` must be fewer than the strategy's number of stocks, or it could never signal.
- `buy_and_hold` cannot sit beside another signal or ranking rule, because it already buys the whole list.
- A strategy with `buy_and_hold` cannot set `include_watchlist`, or it would buy every stock on the watchlist.
- `trend_blend` must be its strategy's only rule, because it also decides how much to hold. Its strategy lists exactly one stock or fund, with no coin, no `runs` and no `include_watchlist`.
- `trend_blend`'s `step` must be less than its `max_share`, or it would never buy.

## Rule types

Every rule type sherwood knows is below. `sherwood rules` prints the same list from the code you are running, and a test fails if this page and the code ever disagree.

### `moving_average_cross`

**Kind:** signal rule.

Buys when the fast average of closes crosses above the slow one, and sells a holding when it crosses below.

| Setting | Accepted values | Meaning |
|---|---|---|
| `fast_days` | a whole number from 2 to 299 | days in the fast average |
| `slow_days` | a whole number from 3 to 300 | days in the slow average; more than `fast_days` |

It needs `slow_days` + 1 days of prices. It says buy (or add) on the day the fast average moves above the slow, and sell on the day it moves below. Every other day is no change, with a reason such as `its 20-day average is above its 50-day average`.

### `breakout`

**Kind:** signal rule.

Buys when a close clears the highest high of the previous days, and sells a holding when a close falls through the lowest low of the previous exit days.

| Setting | Accepted values | Meaning |
|---|---|---|
| `days` | a whole number from 2 to 300 | days of highs a close must clear to buy |
| `exit_days` | a whole number from 2 to 300 | days of lows a close must fall through to sell |

It needs the larger of `days` and `exit_days`, plus 2, days of prices. It says buy on the first close above the highest high of the previous `days` days, such as `closed at 10.50, above its 50-day high of 10.00`, and sell a holding on the first close below the lowest low of the previous `exit_days` days.

### `momentum_ranking`

**Kind:** ranking rule.

Ranks the strategy's stocks by their change in close; buys those that move into the top ranks, trims holdings that fall out of them and sells holdings that fall below the exit rank.

| Setting | Accepted values | Meaning |
|---|---|---|
| `days` | a whole number from 2 to 300 | days the change in close is measured over |
| `top` | a whole number from 1 to 50 | ranks that buy; fewer than the strategy's stocks |
| `exit_rank` | a whole number from 1 to 100 | the lowest rank a holding may fall to before it is sold; at least `top` |

It needs `days` + 2 days of prices. Each stock's score is its latest close divided by its close `days` trading days earlier, ranked best first, with ties broken by symbol. A stock is ranked only if it has enough prices and a price for the latest date; any other stock gets no change with a reason. On the day a stock moves into the top `top` ranks it is bought (or added to). On the day a holding falls out of the top `top` it is trimmed, and on the day it falls below `exit_rank` it is sold; when both happen on the same day, it is a sell. The reason gives the rank, such as `rose to rank 2 of 6 by its 120-day change, into the top 3`.

### `pullback`

**Kind:** signal rule.

Buys a close some way below its recent high close while it is still above its trend average, and sells a holding when a close falls below that average.

| Setting | Accepted values | Meaning |
|---|---|---|
| `trend_days` | a whole number from 2 to 300 | days in the average a close must stay above |
| `high_days` | a whole number from 2 to 300 | days of closes the pullback is measured from |
| `pullback` | a fraction above 0 and below 1, such as 0.05 for 5% | how far below that high close a close must be to buy |

It needs the larger of `trend_days` and `high_days`, plus 1, days of prices. It says buy on the first day the close is at least `pullback` below its highest close of the last `high_days` days (today included) **and** still above its `trend_days` average. It sells a holding on the first close below that average.

### `fixed_stop`

**Kind:** stop rule.

Sets a holding's stop a fixed share below its average cost, and sells it when it closes at or below the stop.

| Setting | Accepted values | Meaning |
|---|---|---|
| `distance` | a fraction above 0 and below 1, such as 0.05 for 5% | how far below the average cost the stop sits |

The stop is the average cost times (1 − `distance`), rounded to the cent. A holding that closes at or below it gets a sell, such as `closed at 90.00, at or below its stop of 90.00`. Otherwise it is no change, such as `its stop is 90.00, 10% under its cost of 100.00`. The stop is set either way.

### `trailing_stop`

**Kind:** stop rule.

Sets a holding's stop a fixed share below its highest close since it was bought, never lowering it, and sells it when it closes at or below the stop.

| Setting | Accepted values | Meaning |
|---|---|---|
| `distance` | a fraction above 0 and below 1, such as 0.05 for 5% | how far below the highest close since buying the stop sits |

The stop is the highest close since the holding was bought times (1 − `distance`), rounded to the cent, and it never moves down. It sells as `fixed_stop` does. When `size_by_risk` sizes a new buy, it uses the stop this rule would give on the day of the signal: that day's close times (1 − `distance`).

### `size_fixed_amount`

**Kind:** sizing rule.

Sizes each buy to spend at most a fixed dollar amount, rounded down to the share policy.

| Setting | Accepted values | Meaning |
|---|---|---|
| `amount` | a dollar amount above 0 with at most two decimal places | the dollar amount each buy spends at most |

The share count is `amount` divided by the buy's limit price, rounded down to whole shares, or to six decimal places of a share when `fractional_shares` is on. Keep `amount` no larger than the `max_order_value` limit, or the risk check refuses those buys.

### `size_by_risk`

**Kind:** sizing rule.

Sizes each buy so that a fall from its price to its stop loses at most a share of the strategy's capital, rounded down to the share policy.

| Setting | Accepted values | Meaning |
|---|---|---|
| `risk_per_trade` | a fraction above 0 and below 1, such as 0.05 for 5% | the share of the strategy's capital a buy may lose if it falls to its stop |

The strategy's capital is the value of its book: its cash plus its shares at their last closes. In a back-test it is the strategy's starting capital. The share count is that capital times `risk_per_trade`, divided by the gap between the buy's limit price and the stop its stop rules would give it, rounded down. For example, with a strategy capital of 4,000.00, a `risk_per_trade` of `0.01`, a limit of 50.00 and a stop of 45.00, the buy risks 40.00 and is for 8 shares. A stop at or above the price gives no shares.

### `overnight_hold`

**Kind:** signal rule.

Holds a stock or coin between two of its strategy's runs: buys at the buy_at run when it is not held and sells at the sell_at run when it is, such as a coin bought near the US close and sold before the next US open.

| Setting | Accepted values | Meaning |
|---|---|---|
| `buy_at` | a time of day written HH:MM in US Eastern time, such as "15:55" | the run, US Eastern, at which a stock not held is bought, such as "15:55" near the US close |
| `sell_at` | a time of day written HH:MM in US Eastern time, such as "15:55" | the run, US Eastern, at which a holding is sold, such as "09:25" before the next US open |

Both times must be among the strategy's `runs:`, and they must differ; write them in quotes. At any other run, and in the after-close run or a back-test on daily closes, the rule gives no change: it trades only at set times of day. An order a run makes goes out at the strategy's next run, and on paper it fills against the price checked at the run after that. So give each time two runs straight after it. For example, with `runs: ["09:20", "09:25", "09:30", "15:50", "15:55", "16:00"]`, `buy_at: "15:50"` and `sell_at: "09:20"`, the 15:50 run decides the buy, it goes out at 15:55 and fills at the 16:00 price; the next day's 09:20 run decides the sell, it goes out at 09:25 and fills at the 09:30 price. A back-test on intraday bars replays exactly this (see [Intraday back-tests](#intraday-back-tests)).

### `buy_and_hold`

**Kind:** signal rule.

Holds every stock on the strategy's list: buys each one it does not hold, never adds or trims, and sells a holding only when the stock leaves the list. Stop rules still sell; after any sell it waits before buying that stock again.

| Setting | Accepted values | Meaning |
|---|---|---|
| `rebuy_after_days` | a whole number from 1 to 300 | trading days to wait after selling a stock before buying it again |

Unlike the other signal rules, it says buy on every day a listed stock is not held, so a buy you decline is proposed again the next day. Put filter rules beside it to choose which listed stocks it buys. A holding that is no longer in the strategy's `stocks` gets a sell, such as `no longer on the strategy's list`, at the next run. After the strategy sells a stock, for any reason, it waits `rebuy_after_days` trading days before buying it again, such as `sold on 2026-03-02; waits 60 trading days to buy again, and 12 have passed`. In a back-test the wait counts the replay's own sells.

### `dividend_history`

**Kind:** filter rule.

Lets a stock be bought only if it has paid a cash dividend at least every 400 days, without a break, for at least the set number of years.

| Setting | Accepted values | Meaning |
|---|---|---|
| `years` | a whole number from 1 to 20 | years in a row the stock must have paid |

The stock passes with a reason such as `has paid dividends for 14 years in a row`. It fails when its latest dividend went ex more than 400 days ago, when the run of payments is shorter than `years`, or when its dividend record does not reach back `years` years.

### `dividend_no_cut`

**Kind:** filter rule.

Lets a stock be bought only if, over the set number of years, no year's dividends per share were lower than the year before's.

| Setting | Accepted values | Meaning |
|---|---|---|
| `years` | a whole number from 1 to 19 | years back in which no year's dividends may be lower than the year before |

Years are counted by date, back from half the stock's usual gap between payments after its latest one, so a payment that drifts by a few weeks stays in its own year, and a change of schedule, such as two payments a year becoming four smaller ones, still shows as a cut. Special payments are left out, so a one-off payment does not make the year after it look like a cut, and the reason names any it left out. A payment counts as special when it is an extra one off the stock's schedule: more than twice the median of the stock's other payments within 400 days either side, and closer to its nearest payment than half the usual gap between those others. A special paid on a regular payment's date and reported as one amount cannot be told apart, so the year after it can still look like a cut. A dividend raised to more than twice its old amount is not special if it is paid on the schedule. Amounts are per share after splits. Only years the record fully covers count, and the record must reach back `years` + 1 years.

### `min_dividend_yield`

**Kind:** filter rule.

Lets a stock be bought only if its last year's dividends are at least min of its latest close.

| Setting | Accepted values | Meaning |
|---|---|---|
| `min` | a fraction above 0 and below 1, such as 0.05 for 5% | least yield: the last year's dividends per share over the latest close |

The last year's dividends are the latest year as `dividend_no_cut` counts one. A stock that has not paid within 400 days yields nothing and fails.

### `max_payout_ratio`

**Kind:** filter rule.

Lets a stock be bought only if its last year's dividends per share are at most max of its earnings per share over the last twelve months.

| Setting | Accepted values | Meaning |
|---|---|---|
| `max` | a fraction above 0 and below 1, such as 0.05 for 5% | most of its earnings per share it may pay out in dividends |

Earnings per share are diluted where the filings give them, basic otherwise. A stock with earnings at or below zero fails.

### `max_pe`

**Kind:** filter rule.

Lets a stock be bought only if its latest close is at most max times its earnings per share over the last twelve months.

| Setting | Accepted values | Meaning |
|---|---|---|
| `max` | a number above 0 and at most 1000, such as 25 or 1.5 | highest price to earnings: the latest close over the last twelve months' earnings per share |

A stock with earnings at or below zero fails, with the reason `its earnings per share are not above zero`.

### `min_return_on_equity`

**Kind:** filter rule.

Lets a stock be bought only if its net income over the last twelve months is at least min of its shareholders' equity.

| Setting | Accepted values | Meaning |
|---|---|---|
| `min` | a fraction above 0 and below 1, such as 0.05 for 5% | least return on equity: the last twelve months' net income over shareholders' equity |

Net income is the company's figure for its shareholders. A company that files only the income left for common shareholders after preferred dividends is read from that, which is never more. Equity is the latest balance sheet's. A company whose equity is at or below zero fails.

### `max_debt_to_equity`

**Kind:** filter rule.

Lets a stock be bought only if its long-term debt is at most max times its shareholders' equity.

| Setting | Accepted values | Meaning |
|---|---|---|
| `max` | a number above 0 and at most 1000, such as 25 or 1.5 | highest long-term debt over shareholders' equity, such as 1.5 |

Long-term debt is the total from the latest balance sheet that gives it, or its long-term and current parts added together, with finance leases where the company files them together with its debt. Many companies give their debt only in the annual report, so it is set against the equity on that same balance sheet. A company that reports no long-term debt fails, because sherwood cannot tell no debt from a figure it does not read, and so does one whose latest debt figure is for a period that ended more than 15 months ago.

### `positive_free_cash_flow`

**Kind:** filter rule.

Lets a stock be bought only if its free cash flow (operating cash flow less capital spending) was above zero in each of its latest fiscal years, as many as set.

| Setting | Accepted values | Meaning |
|---|---|---|
| `years` | a whole number from 1 to 10 | latest fiscal years that must each have free cash flow above zero |

Each year needs both figures in the annual report. A company with fewer fiscal years filed than `years` fails, and so does one whose latest fiscal year ended more than 18 months ago.

### `size_share_of_capital`

**Kind:** sizing rule.

Sizes each buy to spend at most a fixed share of the strategy's capital, rounded down to the share policy, so a strategy can weight its stocks equally.

| Setting | Accepted values | Meaning |
|---|---|---|
| `share` | a fraction above 0 and below 1, such as 0.05 for 5% | the share of the strategy's capital each buy spends at most |

The strategy's capital is the value of its book, as for `size_by_risk`. The amount is that capital times `share`, rounded to the cent, divided by the buy's limit price and rounded down. Set `share` a little under the strategy's `max_stock_share`, such as `0.045` under `0.05`, so the buy limit's margin above the close does not take a new holding past the limit.

### `trend_blend`

**Kind:** signal rule.

Holds more of one stock or fund the more of its trends point up, and less when its price swings widely. It sizes its own orders: each day it works out the share of the strategy's capital to hold and trades only the difference.

| Setting | Accepted values | Meaning |
|---|---|---|
| `max_share` | a fraction above 0 and below 1, such as 0.05 for 5% | the largest share of the strategy's capital to hold, when every trend points up and prices are calm |
| `volatility` | a fraction above 0 and below 1, such as 0.05 for 5% | the yearly price swings above which it holds less, such as 0.40 |
| `step` | a fraction above 0 and below 1, such as 0.05 for 5% | how far the holding may sit from its target, as a share of the strategy's capital, before it trades; less than max_share |

It needs 251 days of prices and reads closes only. Each day it asks three yes-or-no questions at each of eight lengths (10, 20, 40, 60, 90, 120, 180 and 250 trading days), 24 in all:

- Is the close above the close that many days ago?
- Is it above the average of that many closes?
- Is it in the top half of the range of closes since that day?

The target is the share answered yes, times `max_share`. When the last 30 days' swings, as a yearly rate, are above `volatility`, the target shrinks in proportion: at twice `volatility` it is half. A target under 2% of `max_share` counts as nothing. The lengths are fixed in the code, because the rule's point is that no one length is picked.

It compares the target with what the strategy holds, as a share of its book's value. A gap wider than `step` makes a buy, an add or a trim for the difference, such as `16 of its 24 trend checks point up and its price swings are 52% a year, so it aims to hold 25.6% of the strategy's money and holds 12%`. When the target is nothing it sells whatever is held. It is a level, so an order that does not fill, or that you decline, is worked out again the next day. While an earlier order for the stock has no final result, it makes no new one. A holding that is no longer in the strategy's `stocks` is sold.

It has no stop: it sells down as trends turn. Set the strategy's `max_stock_share` and `max_sector_share` a little above `max_share`, or the risk check refuses its buys. Its sells are ordinary sells, not protective ones, so two limits can hold back an exit too:

- **`max_order_value`** refuses a sell worth more than it. Set it well above the largest holding you expect, growth included.
- **`daily_loss_limit`** stops the strategy's sells for a session after a day that loses that much. The sell is made again the next day.

A back-test applies neither, so its worst drop assumes every exit goes out.

## Research data the filters read

The filter rules read two kinds of data sherwood keeps for every stock that is on the watchlist, in a strategy's `stocks` or held. Both come from free sources and cost nothing to run.

- **Dividends and splits** come from the primary price source, Tiingo. Once per stock the nightly research data job fetches its record back 25 years, and the after-close fetch then keeps it current, removing one the source has since corrected away. Until the long record is fetched, the dividend filters fail.
- **Company figures** come from the SEC's XBRL company facts, the figures companies file in their 10-K and 10-Q reports. The research data job fetches each stock's once a week. It needs `research.sec_contact` in the settings file, a name and email the SEC asks every program to send; see the [settings reference](settings-and-strategy-files#research).

The rules see the data as it was known on the day they decide: dividends gone ex by then, and figures from filings filed by then. Twelve-month figures are the latest fiscal year plus the year to date since, less the same period a year before. Dividends, earnings per share and the share count are adjusted for splits after them, so they match the split-adjusted closes. A company with several classes of stock has its classes' share counts added up.

Every filter **fails closed**. A stock with no data, data that could not be fetched, or a figure the filter reads for a period that ended more than 15 months ago fails the filter, with the reason in the hold suggestion or on the stock's page. An ETF, a fund or a foreign company has no SEC figures, so it fails every filter that reads them. There is one source for each kind of data, so the price cross-check does not apply to it: a filter only holds a buy back, and never makes an order.

Each stock's page shows the same data in its Fundamentals, Results and Dividends cards.

## Commands that check and test a strategy

These run on any computer with Go and a checkout of the repo, such as your Mac. Build the binary once with `go build -o ~/sherwood-setup/sherwood ./cmd/sherwood` from the repo root, or use `go run ./cmd/sherwood` in its place. None of them opens sherwood's database, reads the settings file or reaches a broker. [Set up and back-test a strategy](../how-to/set-up-and-back-test-a-strategy) walks through them in order.

### `sherwood rules`

Prints every rule type, its kind, what it does and every setting with its accepted values, followed by the checks across a strategy's rules. It takes no flags. It is the same list as this page, read from the code you built.

### `sherwood check-strategy`

| Flag | Meaning |
|---|---|
| `-strategy FILE` | The strategy file to check. Defaults to `SHERWOOD_STRATEGY`, or `/data/strategy.yaml` when that is unset. |

Checks the file exactly as sherwood does when it starts: the file's shape, the limits, every rule's settings and the checks across rules. On success it prints `<file> is valid. sherwood would start with it.`, the file's hash and one line per strategy. It adds a `note:` line for a strategy with no sizing rule (it never buys), no stop rule (its holdings get no protective stop) or no signal or ranking rule (nothing tells it when to buy). On failure it lists every problem and exits with a non-zero status.

### `sherwood fetch-bars`

| Flag | Meaning |
|---|---|
| `-out DIR` | The folder to write the bars files into. It is created if missing. Required. |
| `-from DATE` | The first date to fetch, as `YYYY-MM-DD`. Required. |
| `-to DATE` | The last date to fetch. Defaults to the last trading date whose session has closed. |
| `-strategy FILE` | The strategy file whose stocks to fetch. Defaults as for `check-strategy`. |
| `-token-file FILE` | A file holding your Tiingo token. Defaults to the `SHERWOOD_TIINGO_TOKEN` environment variable. |
| `-sec-contact CONTACT` | Your name and email, sent to the SEC as it asks, for the SEC figures in the research files. Defaults to the `SHERWOOD_SEC_CONTACT` environment variable. Only the filter rules read the SEC figures. |
| `-no-research` | Optional. Writes no research files, saving one Tiingo request a stock. The back-test then counts no dividends, and every filter rule fails. |
| `-crypto-interval FREQ` | Optional. Fetches each coin's intraday bars at this Tiingo frequency, such as `30min` or `1hour`, from Tiingo's crypto endpoint, for an [intraday back-test](#intraday-back-tests). Left out, a coin gets daily bars like a stock. |
| `-chunk-days N` | With `-crypto-interval`, the days of bars asked for in one request, 1 to 366. Defaults to 90. |

Writes one bars file for every stock and coin in every strategy, from Tiingo, with the same split adjustment sherwood uses on the NAS. Prices are adjusted for splits but not for dividends. A coin's daily bar is its UTC calendar day, every day of the week. The token is never taken as a flag value, and a token file that anyone but you can read is refused. Each stock costs one Tiingo request, and a coin's intraday bars one request per `-chunk-days` days; the free plan allows 50 an hour and 1,000 a day, so five years of 30-minute bars for one coin at the default 90 days is 21 requests. Lower `-chunk-days` if Tiingo returns fewer bars than the range asked for. The first error stops the run and leaves no half-written file.

Unless you give `-no-research`, it also writes a [research file](#research-files) for every stock: one more Tiingo request for its dividends and splits over 25 years, and, with a contact, one SEC request for its figures. So a stock costs two Tiingo requests, and a file of more than 25 stocks needs more than an hour of the free plan: fetch it in parts. Without a contact the files hold no SEC figures, and when a strategy has a filter rule it says so.

### `sherwood backtest`

| Flag | Meaning |
|---|---|
| `-bars DIR` | The folder of bars files. Required. |
| `-capital AMOUNT` | Optional. Starts every strategy with this many dollars, above zero with at most two places, such as `10000.00`, in place of its own `capital`. Left out, each strategy starts with its own `capital` from the file. |
| `-strategy FILE` | The strategy file to test. Defaults as for `check-strategy`. |
| `-from DATE` | The first trading date to replay. Defaults to the first bar. Bars before it are used only as history. |
| `-to DATE` | The last trading date to replay. Defaults to the last bar. |
| `-trades` | Also lists every filled order under its strategy, with the rule's reason and the fill's reason. |

Replays the bars through the strategy's rules and the paper fill model, one strategy at a time, and prints a report. A strategy whose coins have intraday bars in the folder is replayed at its run times instead of on daily closes. The same inputs always print the same report, byte for byte.

## Bars files

The back-tester reads one file per stock or coin, named `<SYMBOL>.csv`, such as `TECH1.csv` or `CRYPTO:BTC.csv`, from the bars folder. `fetch-bars` writes them, or you can write your own.

```text
Date,Open,High,Low,Close,Volume
2024-01-02,101.20,103.45,100.80,102.90,1250000
2024-01-03,102.80,104.10,102.10,103.70,980000
```

- The header is exactly `Date,Open,High,Low,Close`, with an optional `,Volume` at the end.
- One row per trading date, oldest first, with dates as `YYYY-MM-DD`.
- Prices are plain decimals. More than two decimal places are rounded to the cent, halves away from zero.
- Each row must make sense on its own: the high is the highest price of the day and the low the lowest.
- The prices must already be adjusted for splits, or a split looks like a crash.
- A coin's dates are UTC calendar days, every day of the week, and its prices keep every decimal place.

A coin's file may instead hold intraday bars, headed `Time`:

```text
Time,Open,High,Low,Close
2024-01-02T14:30:00Z,45012.5,45120,44980.25,45100.75
2024-01-02T15:00:00Z,45100.75,45210,45050,45190.5
```

- The header is exactly `Time,Open,High,Low,Close`, with an optional `,Volume` at the end.
- Each time is when the bar starts, written in RFC 3339 (`2024-01-02T14:30:00Z`), oldest first.
- Prices are exact decimals, kept to every place given.

## Research files

For the filter rules and the dividends a holding is paid, the back-tester reads `<SYMBOL>.research.json` from the bars folder when it is there: the stock's dividends and splits, how far back its dividend record reaches, and the SEC facts its figures are worked out from. `fetch-bars` writes it; it is not meant to be written by hand. A stock with no research file fails every filter and is paid no dividends. The back-test applies the data as the live rules do, as it was known on each day, so a stock is never bought on a filing that came out later.

## How a back-test works

The back-test steps through every date on which any of a strategy's stocks has a bar. On each date, in this order:

1. Every dividend that went ex since the previous date is added to the cash, on the shares held as the day began. Shares sold at that day's open are paid; shares bought that day are not.
2. The orders made after the previous close are worked against the day's prices: sells at the open first, then resting stops, then buys.
3. Every holding is valued at its latest close.
4. After the close, the rules run on the prices up to and including that day, and what they say becomes the next day's orders.

A signal from one day's close can fill on the next trading day at the earliest, so the back-test never sees a price before it would have happened.

A coin's dates are every calendar day, as its daily bars are. It has no resting stop: its stop rules are checked at each close, and a stop's sell goes at the next open.

### Intraday back-tests

A strategy whose coins all have intraday bars is replayed at its `runs:` times, on every day with `days: every_day` or on trading days otherwise. At each run, in this order:

1. The run's price for a coin is the close of the latest bar that started before the run, within the 24 hours before it.
2. The orders sent at the previous run are worked against that price by the paper broker's run rules: a limit buy fills at the run price if it is at or below the limit, a limit sell if it is at or above. What does not fill expires.
3. The orders made at the previous run are sent. A buy counts as approved.
4. The rules run on the daily bars before the run's date, built from the intraday bars by UTC day, with the run's price as the latest point and the run's time, which `overnight_hold` reads. A buy becomes a limit buy `buy_limit_margin` above the run price, and a rule's sell a limit sell the same margin below it; both go out at the next run. A stop's sell goes out at this run.

Each day's value is taken at its last run. The report adds a `Runs:` line, and with `-trades` each fill shows its time of day.

To back-test five years of a coin at its runs, fetch 30-minute bars and replay them. The token comes from a file only you can read:

```sh
sherwood fetch-bars -strategy <strategy-file> -out <bars-dir> -from 2021-12-01 -to 2026-12-01 \
  -token-file <token-file> -crypto-interval 30min
sherwood backtest -strategy <strategy-file> -bars <bars-dir> -trades
```

### Orders and fills

- **A buy** is a day limit order at the last close times one plus the strategy file's `buy_limit_margin`, rounded to the cent, sized by the strategy's sizing rule at that price. It fills at the open if the open is at or below the limit. Otherwise it fills at the limit only if the day's low went **below** the limit. A low that only touches the limit is not a fill, because a touch does not prove a seller met the order. A buy that does not fill expires.
- **A stop** rests from the day after the holding is bought. It fills at the open if the stock opens at or below the stop, and otherwise at the stop if the day's low **reaches** it.
- **A rule's sell or trim** fills at the next open. A trim sells half the holding, rounded down; a one-share holding under whole shares cannot be trimmed. A `trend_blend` trim sells only down to its target.

Fills are all or nothing.

**A coin's fill pays a fee** from the fee table in the code, by the strategy's `crypto_fees` (see the [settings reference](settings-and-strategy-files#crypto-in-a-strategy)). Its exchange tier is worked out from the strategy's own fills in the 30 days before. A buy's fee is part of its cost, and a sale's comes out of its proceeds; a buy is sized so its cost and fee fit the cash. Stocks pay no fee.

### Limits a back-test applies, and those it does not

Each strategy trades only its own capital, its `capital` from the file or the `-capital` amount, with no margin. That capital does not grow with profits during the run, except for `trend_blend`, which sizes from the strategy's value that day, as the daily run does. A buy that would cost more than the cash not yet promised to earlier buys is blocked, and so is a buy of a new stock that would take the strategy past its own `max_holdings`.

**The back-test does not apply** `max_order_value`, `max_stock_share`, `max_sector_share`, `max_orders_per_day` or `daily_loss_limit`, whether set at the top level or by a strategy. On the NAS the risk check applies every one of them, against each strategy's own book, so it may refuse orders the back-test filled. In particular, check that every `size_fixed_amount` amount is within `max_order_value` yourself, because the back-test will not warn you.

### The report

For each strategy the report gives:

- **Return:** the final value, cash plus holdings at their last close, against the strategy's capital. The cash includes the dividends paid.
- **Max drawdown:** the largest fall from an earlier high in the daily value, as a share of that high.
- **Win rate:** the share of sells, trims and stops included, that sold above the average cost of the shares sold. Dividends are not part of it. Holdings still open at the end are not counted.
- **Turnover:** the value bought plus the value sold, halved, over the average daily value. 1.00 means the strategy traded its whole value once.
- The orders filled and unfilled, the buys blocked for cash, for `max_holdings` or for want of a sizing rule, and the stocks held at the end.
- **Crypto fees:** the fees the coin fills paid, when there were any.
- **Dividends:** the dividends paid on the strategy's holdings and how many payments, or `not counted` when none of its stocks has a research file. Stocks without one are named. With `-trades`, each payment is listed by its ex-date, before that day's fills.
- **Filter data:** for a strategy with filter rules, each stock whose research data starts after the first day replayed, or is missing. Its filters fail until the data starts, so its early days are not a fair test.

Every figure is worked out in exact decimals and rounded to two places in the report. The report itself says it is a replay of past prices, not a forecast and not financial advice.

### What a back-test leaves out

A back-test only shows how the rules would have behaved on past prices. It pays each dividend in cash on its ex-date, though the company pays it some weeks later, and never reinvests it. Its fills follow sherwood's paper fill model rather than a real market, and a list of stocks chosen today, because they are well known today, makes the past look better than it would have looked at the time. Tuning settings until the past looks best mostly fits the past. Treat the results as a description of the rules, not a promise about the future.

## Related

- [Set up and back-test a strategy](../how-to/set-up-and-back-test-a-strategy) runs the setup skill and these commands step by step.
- [Settings and strategy file reference](settings-and-strategy-files) explains the limits, the watchlist and the rest of a strategy.
- [Sherwood Design](../designs/sherwood) explains why trades come only from written rules and why every order passes the risk check.
