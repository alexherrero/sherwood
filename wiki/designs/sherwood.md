---
title: Sherwood Design
status: final
visibility: published
author: repository owner
contributors: []
created: 2026-11-15
updated: 2026-11-15
last_major_revision: 2026-11-15
prd:
project:
---

# Sherwood Design

## Context

### Objective

Sherwood is a small investment tool that runs on a home NAS and that you open from your phone. It runs up to 10 strategies in one broker account, each with at most 50 holdings in its own book in any mix of stocks, ETFs, bond ETFs and crypto, keeps a feed of possible next picks written by an AI, and places trades through a broker by fixed, written rules. It exists so that one person can run a spread of rule-based trades safely, with hard limits that hold even when a rule or the AI is wrong. This design describes the rewrite that replaces the archived v1 code.

### Background

The first sherwood was a Go proof-of-concept, kept in [`v1/`](https://github.com/alexherrero/sherwood/tree/main/v1). An audit of it found mistakes that could not be repaired in place: money held as floating point, a risk check that was optional and unwired, and order handling with no protection against a retry buying twice. A second design, [Sherwood v2](https://github.com/alexherrero/sherwood/blob/fa1dfec036dc9610a7fc5766976c2d385d43d485/wiki/designs/sherwood-v2.md), answered that audit with a large platform: the whole S&P 500 on streaming data, crypto, Postgres and an AI chat agent. It was never built. This design starts again from scratch at a much smaller size, and it keeps the v2 design's foundations and the lessons of the [v1 audit](../../docs/retros/v1-tech-debt.md).

Sherwood runs in one Docker container on the home NAS. You reach it only over your Tailscale tailnet, through Tailscale Serve, the same way the NAS serves its other apps; nothing opens on the router. Trades go to Robinhood, which has no official API for stocks, so sherwood uses an unofficial route that can break without warning. That fact drives much of the design: the broker sits behind one small adapter that can be swapped, and any broker error stops trading. The nightly AI research runs on a Mac under your existing Claude subscription and sends its results to the NAS. The repo is public, so it holds the engine and the rule library; your strategies, limits, watchlist and holdings live only in the NAS's own configuration and database.

The running cost is meant to be zero. Prices are free end-of-day data and news is free (company filings and public news feeds). The rules trade a few times a week at most, so nothing needs minute-by-minute prices. The AI runs on a subscription you already pay for, and the NAS is already running. One person builds and runs it, so the design favours few moving parts over flexibility.

## Design

### Overview

Sherwood runs in one container on the NAS, and you use it through an app installed on your phone. Every trading day, after the market closes, it fetches that day's prices, runs your written rules over them, and turns what the rules say into signals: buy this, sell that, hold. Each signal becomes an order record. A buy waits on the phone app until you tap to approve it. A protective sell, such as a stop-loss, goes through on its own, so a fast drop is not held up waiting for you. Every order, whatever made it, passes through one risk check just before it is sent, and the risk check enforces hard limits on how much any stock, any order and any day may carry.

Alongside the trading, a research job on the Mac reads the news and writes a feed: short, sourced cases for candidate stocks, notes on each stock you hold, and a plain-words explanation of each signal the rules made. The feed is data and nothing else. **The AI never creates, approves or sends an order.** Only the rules create orders, only you approve buys, and only the execution layer talks to the broker. A candidate in the feed becomes tradable only when you add it to your watchlist with a tap, and even then the rules decide whether to buy it and you approve the buy.

Sherwood starts in paper mode. In paper mode it simulates its own fills against the real prices of each day as they arrive, because Robinhood has no practice account. When the paper record has held up for several weeks, you switch it to live mode with a small amount of money. A stop switch on the phone app halts everything at any time, and any broker error or unexplained difference with the broker throws the same switch automatically.

### Infrastructure

Sherwood is a Go application with a small Python helper for the broker calls, packaged together as one Docker container and run with Docker Compose on the primary NAS, which runs Unraid. The Go application does everything except talk to Robinhood: it serves the phone app, runs the scheduled jobs, the rules engine, the risk check and the execution layer. The Python helper is the one piece that talks to Robinhood, because the unofficial route is maintained as a Python library. Its database is a single SQLite file in the container's application-data folder on the NAS. The host's Tailscale gives the app its own HTTPS port on the NAS's Serve name; the container publishes its web port on the host's loopback address only, so Tailscale Serve is the one way in.

| Piece | Where it runs | What it does |
|---|---|---|
| Go application | NAS, in the `sherwood` container | Serves the phone app, runs the scheduled jobs, the rules engine, the risk check and the execution layer, and owns the database. |
| Broker helper (Python) | NAS, in the `sherwood` container | Makes the Robinhood calls for the execution layer over a local socket, and runs the one-time broker login. It is the only process that reads the broker secrets. |
| Phone app | Your phone, installed from the page | An installable web app on your home screen: approvals, the stop switch, the portfolio, the feed and notifications. |
| SQLite database | NAS application-data folder | Holds prices, signals, orders and their history, fills, holdings, the feed, job runs and settings changes. |
| Broker settings file | NAS application-data folder, owner-only | Holds the broker login, its second-factor setup and the session token, readable only by the broker helper. It is never in the repo, the vault, a log or a test fixture. |
| App settings file | NAS application-data folder, owner-only | Holds the allowed tailnet login, the approval devices, the feed token and the notification keys. |
| Strategy file | NAS application-data folder | Holds your strategies, limits and watchlist, written by the setup skill. |
| Tailscale Serve | NAS host | Gives the phone app HTTPS on the tailnet and tells sherwood which tailnet user is calling. |
| Research job | Mac (launchd) | Runs the AI research under your Claude login, then uploads the feed to the NAS. |
| Setup skill | Mac, run by you | Interviews you and writes a strategy file for this install. |

The jobs run on a fixed schedule in the exchange's own time zone (US Eastern), on trading days only, using an exchange calendar so holidays and half days are handled.

| When | Job | Needs the Mac? |
|---|---|---|
| 09:00 ET, trading days | Reconcile with the broker: compare holdings, cash and open orders; halt on any difference. | No |
| 09:35 ET, trading days | Send today's approved orders from strategies without `runs:`: buys as day limit orders, sells at the open. | No |
| Each of a strategy's `runs:` times, ET | For a strategy with its own schedule: check both sources' current prices, settle or call off the orders sent at its last run, send the approved orders due now, run its rules with the run's price as the latest point, and propose orders for its next run. | No |
| Every 15 minutes in market hours | In live mode, check open orders at the broker. | No |
| 20:15 ET, every day, when a strategy lists a coin | Crypto close: fetch each coin's daily bar for the UTC day that has just closed from both sources, cross-check it and store it. | No |
| 16:30 ET, trading days | Fetch the day's prices, cross-check them, value the portfolio, run the rules of strategies without `runs:`, create signals and update protective stops. | No |
| Nightly, while the Mac is awake | Research job: download the export, read the news, write the feed, upload it. | Yes |
| When a feed is uploaded | Validate the feed and store it, in one transaction, as it arrives. | No |
| 02:00 local, daily | Back up the database to the NAS backup share. | No |
| When you tap | Approve or decline a buy, add a candidate to the watchlist, throw or reset the stop switch, tighten a limit. | No |

**A strategy may run on its own hours.** With `runs:` (one to six times, US Eastern) it is evaluated at each of those times instead of after the close, on trading days. The market hours live in one table in the clock package: the stock market's 23/5 session opens Sunday at 21:00 ET, pauses every day from 20:00 to 21:00, and closes Friday at 20:00, with the regular session 09:30 to 16:00 inside it and holidays and half days applied. A run in the overnight session (21:00 or later) belongs to the next trading date and is held the evening before it, so Monday's runs start on Sunday evening. A time the market is never open, 20:00 to 21:00, is refused at start. Each run is recorded in `job_runs` like the after-close job, and its input hash includes the run's checked prices.

At a run, both price sources give a current price for every stock the strategy holds or watches, recorded in `run_prices`. A quote older than 15 minutes is stale. A stock without an agreed current price gets no signals that run; a held stock whose sources disagree halts trading with cause `price_disagreement`. The rules still read daily bars, with the run's checked price added as the latest point. An order the run proposes goes out at the strategy's next run, as a limit order within the buy limit margin of that run's price: a buy above it, a trim or exit as a limit sell below it. Outside the regular session it is marked extended-hours, the only orders the broker takes then. It is good until the run after, where it is called off if still open; the paper broker fills it against that next run's price, or expires it. After downtime only the latest due run works: the earlier ones skip, so no order lands in a later run's window. A strategy without `runs:` behaves exactly as before.

**Crypto.** A strategy can hold coins, written `CRYPTO:BTC` in its `stocks:`, beside stocks and funds or alone. Only coins on the allowed list in the code (Bitcoin and Ether) are accepted, each one priced around the clock by both free sources; each lists its quantity and price increments, and quantities are fractional, stored as exact decimals to eight places.

- **Prices.** A coin is priced only at a strategy's own runs, so a strategy holding one must set `runs:`. Its run price comes from both sources and is cross-checked like a stock's, with the same halt for a held coin. Its daily bar is the UTC calendar day, 00:00 to 00:00 UTC, stored by the crypto-close job every day and checked in `crypto_checks`.
- **Schedule.** The hours table lists crypto as always open. A strategy holding only coins may set `days: every_day`, and its runs then happen on weekends and holidays too.
- **Orders.** A coin's orders are limit orders, never extended-hours; buys wait for approval and pass the risk check like a stock's.
- **Stops.** The broker holds no stop for a coin. At each run the stop rules are checked against the run's checked price, and a coin below its stop gets a protective limit sell that goes out at that same run, with no approval, and fills or expires at the next.
- **Broker.** The broker interface gains crypto place, cancel and look-up calls. The broker helper makes them through the same pinned library, against the broker's crypto endpoints.
- **Fees.** The paper broker and the back-test charge each coin fill from the broker's published crypto fee schedule, a table in the code: exchange routing tiered by trailing 30-day volume at the standard or reduced rate, or market-maker routing as a spread. The tier comes from the strategy's own fills; the default is exchange routing at the standard rate, what an API order pays.
- **`paper_only`.** A strategy with `paper_only: true` stays on the paper broker in live mode: its orders, cancels and look-ups go to the paper ledger, and reconciliation leaves its paper fills out of the comparison with the broker. Live mode refuses to start while a strategy holds a coin without it, so crypto never reaches the live adapter.

The trading path depends only on the NAS, the broker and the price sources. When the Mac is asleep the feed goes stale, and trading carries on with the rules' own short reasons in place of the AI's explanations.

### Detailed Design

#### Money, time and determinism

All money, prices and share counts are exact decimal values, never floating point: a decimal type in the Go application and Python's `Decimal` in the broker helper. SQLite has no decimal type, so they are stored as text and read back as decimals; storing them as SQLite numbers would quietly turn them into floats. They travel as strings in JSON, including between the Go application and the broker helper. Rounding follows one written policy: prices to the cent, share counts to whole shares unless fractional shares are turned on in the strategy file.

Nothing in the rules, the risk check or the scheduler reads the wall clock directly. They are given a clock, and the tests give them a fake one. A rules run is a pure function of the day's prices, your holdings, the strategy file and the trading date, so running it twice on the same inputs gives the same signals and the same order keys. Each job run is recorded with its trading date and a hash of its inputs. If the container was down when a job should have run, it catches up in order on start, and a catch-up never sends a buy into a session other than the one it was approved for.

#### The rule library and strategies

The code holds a library of rule types with no settings of their own: for example a moving-average cross, a breakout above a recent high, a momentum ranking, a pullback within an uptrend, a fixed stop-loss, a trailing stop, and position-sizing rules by fixed amount or by risk. A strategy is a named set of these rules with their settings, the stocks it may trade, and the dollars it starts with (its `capital`). A strategy can also opt in to the watchlist (`include_watchlist: true`), and then its rules run over every stock on the watchlist in force as well as its own stocks. The watchlist in force is the strategy file's watchlist plus the candidates you have added from Portfolio's AI Ideas since the file last changed. A strategy that does not opt in never looks at the watchlist. Strategies live in the strategy file on the NAS, never in the repo.

**Each strategy keeps its own book inside the one broker account:** its shares of each stock at its own average cost, and its cash. The account-wide holdings and cash stay the record reconciled with the broker, and the books of each snapshot add up to it exactly. Every fill is booked to the strategy named on its order. A strategy's rules see only its own book, its trims and exits size from its own shares, and the risk check refuses a buy that costs more than its book's free cash. Shares and cash no strategy owns sit in the `unassigned` book, which the strategy file reserves: imports land there, and its shares get no signals but keep a stop. Each strategy is given its `capital` in dollars from the unassigned cash, whole, at the first after-close run with enough unassigned cash; until then it waits, and Settings says so. After you change a capital, `sherwood fund-books` moves only the difference between the file's capital and the capital given so far: a raise is taken whole or not at all, a lowered capital gives cash back as far as the book's cash goes, and gains and losses stay in the book. Imported shares move to a strategy with `sherwood assign-holding`. Because the account also holds stocks you manage by hand, every limit is measured against a strategy's own book, never the account. A move between books changes no account total, so it writes the newest snapshot's books again as a new revision instead of a new snapshot.

Each rule produces one of four outcomes for a stock on a day: buy, add, trim or sell, or no change. The same outcome drives the hold, add or trim suggestion shown beside each holding, so the suggestions are rule-made too. Every signal carries a short mechanical reason written by the rule itself (for example, "closed above its 50-day high"), so a signal is understandable even with no AI note.

Sherwood refuses to start if the strategy file fails validation. Validation checks the file against a schema, checks that every rule type exists, that every limit in the next section is present, and that every strategy has a `capital`. A file that still gives a strategy a `portfolio_share` is refused with a message naming `capital`. Each signal records the hash of the strategy file that made it, so you can always tell which version of your rules made which trade.

The back-tester runs the same rule functions over past prices, with the paper broker filling the orders, and reports return, drawdown, win rate and turnover for each strategy. A strategy should show a back-test before it trades on paper.

#### The setup skill

Strategies are generated per install by an AI setup skill that lives in the repo and runs on the Mac. It asks you about your goals, how much you want to put in, how much loss you can stand and which sectors you want covered. It then writes a strategy file from the rule library, runs the back-tester over it and shows you the results. You copy the file to the NAS yourself. The skill never sees the broker login and never talks to the NAS.

The skill aims for broad coverage: strategies spread across sectors and across kinds of trade (trend-following, pullback buying, defensive holdings), so the portfolio does not depend on one market direction. Its output is a starting point for your judgment, and nothing it writes is financial advice.

#### Orders and their states

Every order is a record that moves through clear states, and every change is appended to an order-history table, so the history of any order can be replayed. The current state is also kept on the order row for quick reads.

| State | Meaning |
|---|---|
| `proposed` | A rule made a signal and the order record exists. |
| `awaiting_approval` | A buy is waiting for your tap. |
| `approved` | You approved it; it waits for the next send window. |
| `declined` | You declined it, or it expired unapproved at the end of its trading day. |
| `blocked` | The risk check refused it; the reason is stored. |
| `submitted` | The execution layer sent it to the broker. |
| `accepted` | The broker acknowledged it. |
| `partially_filled` | Some shares have filled. |
| `filled` | All shares have filled. |
| `cancelled` | It was cancelled, by you, the stop switch, or the broker. |
| `rejected` | The broker refused it. |
| `expired` | A day order ended unfilled. |
| `unknown` | A send or a status check failed and the order's true state is unclear. |

Only the transitions in the state machine are allowed, and an illegal one is an error that halts trading. A protective sell is a sell made by a stop-loss or trailing-stop rule to limit the loss on a holding. Protective sells skip `awaiting_approval` and go from `proposed` straight to the risk check. Every other sell, such as a trim or a rule's ordinary exit, waits for your approval as a buy does.

**Each order has an idempotency key built from its strategy, stock, side, signal kind and trading date,** and the database holds a unique constraint on it. Re-running the signal job, restarting the container or replaying a day therefore finds the existing order instead of making a second one. The key is passed to the broker as the client reference wherever the route accepts one.

A failed send is never retried automatically. If the broker returns an error or a call times out, the order moves to `unknown` and trading halts. The next reconciliation looks the order up at the broker and settles its state, and you reset the stop switch once you have seen the result. This follows the rule that any broker error stops trading, and it means a retry can never buy twice.

Buys are sent as day limit orders, with the limit a small, configured margin above the previous close. Approvals expire at the end of the trading day they were made for. Protective stops rest at the broker as standing stop orders, placed when a holding is opened and moved after each close when a trailing rule raises them. Each book holding a stock keeps its own stop for exactly its shares, so a trim resizes only the trimming strategy's stop, and a stock's stops never cover more shares than are held. Resting the stop at the broker means it protects the holding during the day and even while the NAS is down.

#### The risk check

**Every order passes through the risk check immediately before it is sent, and the execution layer cannot be built without one.** Buys are also checked when they are proposed, so you see on the approval card whether a buy would pass. The limits' values live in the strategy file on the NAS; the code ships no default values and refuses to start if any limit is missing.

Each strategy has its own limits, checked against its own book: its largest order, a stock's largest share of its book, its orders a day, its holdings (at most 50), its largest fall from its peak, its daily loss and its largest share in one sector. A strategy may set any of them in its own `limits` block; those it leaves out come from the file's top-level limits, except `max_holdings`, which every strategy sets for itself. The `sectors` map, the watchlist, the limit price, the same-day rule, the stop switch and the market hours stay file-wide.

| Check | Applies to |
|---|---|
| The largest share of the strategy's book one stock may hold after the order fills | Buys |
| The largest value of a single order, by the strategy's limit | All orders except protective sells |
| The most orders the strategy sends in one trading day | All orders except protective sells |
| The strategy's daily loss limit: when its current shares lost this much from the close before last to the last close, the strategy stops for the next session; a stock without both closes refuses its orders | All orders except protective sells |
| At most the strategy's `max_holdings`, never above 50, in its book after the order fills | Buys |
| The strategy is not paused | Buys |
| The largest share of the strategy's book in one sector, when set | Buys |
| Cash only: a buy may not cost more than the account's available cash or the strategy's own; no margin, no short selling, no options | Buys |
| The stock is on the watchlist or already held | Buys |
| The limit price is within a configured distance of the last close, or of the run's checked price for an order made at a run | Buys and limit sells |
| No buying and selling the same stock on the same day | All orders |
| The stop switch is off and the broker is healthy | All orders except protective sells |
| The market is open, or the order is a resting stop. An order sent at a strategy's run reads the market hours table at that moment, extended hours included; others need the regular session of their trading day | All orders |

Protective sells pass a shorter list on purpose. A sell that cuts a loss should go through on a bad day, so the daily loss limit, the order count, the stop switch and the largest order value do not block it. A holding can grow past the order-value limit through adds and rising prices while staying within its share of its book, and its stop must still cover every share. It still has to be a sell of shares you hold, at no more than the shares you hold, which bounds it on its own.

**A strategy pauses when its book falls its `max_loss_from_peak` below the highest value recorded for it.** The after-close run values each book at the day's agreed closes and raises its peak. A paused strategy's buys are refused; its stops and other sells carry on, and so do the other strategies. You are told with an alert, and only you resume it, from Settings on an approval device, with a reason. A resume starts its peak again from the next close.

You can tighten any limit from the phone app, the top-level ones or one strategy's, and the change applies at once. A top-level tightening reaches every strategy above its new value. Loosening a limit means editing the strategy file on the NAS and restarting, so a loosening is always a deliberate act at the NAS. Every limit change is recorded with its time and its source.

#### The stop switch and automatic halts

The stop switch is a large button on the phone app. Throwing it halts every strategy, declines every buy awaiting approval and cancels every open buy order at the broker. Resting protective stop orders stay in place, because cancelling them would leave your holdings unprotected; a second, separate confirmation cancels those as well. While the switch is on, rules still run and record their signals so you can see what they would have done, but nothing is sent.

Sherwood throws the switch itself when any broker call fails, when an order's state is `unknown`, when reconciliation finds a difference between its records and the broker's, when the price sources disagree about a held stock, or when a state-machine transition is illegal. Each halt is recorded with its cause and evidence, and you are notified. Only you can reset the switch, from the phone app, and the reset is recorded with a reason.

#### The broker adapter

The broker sits behind one small interface: place an order, cancel an order, look up an order, list open orders, list holdings and read cash and account value. There are three implementations.

| Adapter | Used for |
|---|---|
| Paper | Paper mode and back-tests. It fills orders against each day's real prices: a buy fills at the next open if the open is at or below its limit, otherwise at the limit if the day traded through it; a stop fills when the day's low reaches it, at the stop or at the open if the stock opened below it. |
| Robinhood | Live mode. A thin Go client that passes each call to the broker helper, which makes it through an unofficial Python client library pinned to one reviewed version. |
| Fake | Tests. It returns scripted results and errors and never touches a network. |

The paper and fake adapters are written in Go. The broker helper is a small Python process that the Go application starts and watches inside the container. They talk over a Unix socket in the container, one JSON request and one JSON reply per call, and the helper offers only the adapter's operations. The helper never retries a call; it reports every error back to the Go application, which halts trading. If the helper stops or stops answering, that counts as a broker error.

The mode is a setting on the NAS. The Go application starts the broker helper only when the mode is live. It builds the Robinhood adapter and sends real orders only when four things all hold as it starts: the setting names live mode, you have confirmed live mode on the phone app from an approval device, the paper record is at least `min_paper_weeks` long, and no paper deposit is newer than the newest reading from the broker. Weeks spent in live mode waiting for the others do not count as paper trading. Until all four hold, live mode builds no adapter and sends nothing, and Settings and Home say which is missing. The confirmation is recorded in the settings history and names the strategy file; it lapses when the strategy file changes or the mode changes, so going live is always a fresh decision about the file in force. A confirmation takes effect at the next restart. Holdings are first imported through the adapter in a read-only step, before any strategy runs.

You enter the Robinhood login and its second-factor setup yourself, on the NAS, by running the broker helper's one-time login command inside the container. The command writes the credentials and the session token to the owner-only broker settings file, which only the helper reads. When the session expires the helper reports an error, trading halts, and the phone app tells you to log in again. No agent runs this command or reads the file.

Reconciliation runs before each open and after each close. It compares holdings, cash and open orders with the broker's, and any difference halts trading until you look at it. A fill it can't record without guessing a price, such as more shares filling on an order already partly filled when the broker gives only one average price, you record by hand on the NAS with `sherwood settle-order`, using the prices in the broker's app. It goes through the order state machine and the holdings book like any other fill, with you as the actor, and calls no broker.

#### Prices and news

Daily prices come from free end-of-day sources behind a small price-source interface, with one primary source and one cross-check source. If the two disagree on a held or watched stock by more than a configured amount, that stock gets no signals that day and a held stock halts trading for review. A missing day of prices means no signals that day; it never means trading on stale prices. Rules use split-adjusted prices, and a sudden change in a holding's share count at the broker halts trading until you confirm the split.

News is read only by the research job on the Mac, from company filings and public news feeds. The NAS fetches prices and nothing else.

#### The research feed

The research job runs nightly on the Mac under launchd, as other scheduled jobs on the Mac do. It works in three steps.

1. **Fetch the export.** A plain script downloads the research export from the NAS using the feed token. The NAS builds it on request from the database as it stands. The export holds the symbols you hold and watch, their recent prices and today's signals with their rule reasons. It holds no balances, share counts or account details.
2. **Research.** Claude runs headless under your Claude login with a research skill from the repo. It is given only tools to read its inputs, fetch web pages and search the web, and to write files in its own output folder. It has no shell, and no tool that can send anything to the NAS. It writes the feed as a JSON file.
3. **Upload.** The same plain script validates the file against the feed schema and uploads it to the NAS's feed endpoint with the feed token.

The feed holds three kinds of item: a candidate case (a stock not held, with a short case for it and its sources), a holding note (what is happening to a stock you hold, with sources), and a signal explanation (a plain-words account of why a rule made a signal). Every item must cite at least one source link, and items without one are dropped. The phone app shows each link with its domain, so you can check where a claim came from.

The NAS's feed endpoint accepts only this schema and can only add feed rows. The feed module in the code has no path to the execution layer, and a test checks that import boundary. All feed text is shown as escaped plain text, because news pages can carry text written to manipulate an AI, and that text must never become active content on your page.

#### The phone app

You use sherwood through a web app installed on your phone's home screen. The Go application serves it as a progressive web app: server-rendered pages built for a phone screen first, a little JavaScript, an app manifest with an icon, and a service worker. Installed, it opens full-screen like a native app. Tailscale Serve's HTTPS is what lets the phone install it. The service worker caches only the app's shell (its layout, styles and icon); every view loads its data fresh from the NAS, and every action needs a live connection, so you never approve a buy from stale numbers. Five tabs run along the bottom, each an icon above its label: Home, Approve, Portfolio, Activity and Settings. The Approve tab shows how many buys are waiting, and every page's header names the mode, PAPER or LIVE, as a word. The research feed is a page reached from Portfolio rather than a tab.

| Tab | What it shows |
|---|---|
| Home | Top to bottom: a status strip saying Active and the date prices were last checked (or, when trading is halted, every halt with its cause and the stop switch at the top); the buys waiting for approval with the time to approve by and a Review button; the portfolio's value at the latest close, gain or loss and cash; the next scheduled job and when it runs, and the last after-close run. A Stop link in the heading jumps to the stop switch, which sits compact at the bottom on a calm day. In live mode a banner says whether live trading is on and why not. |
| Approve | Each buy waiting for you: the stock, amount, limit price, the rule's reason, the AI's explanation if there is one, and the risk check's verdict. Approve and Decline buttons, one order per tap. |
| Portfolio | A summary with the total, the gain or loss and today's change, then two segments. My Stocks lists your holdings and the watchlist, one row per stock with its rules' word, a 30-day sparkline, its value or close and a signed percentage; each row opens the stock's Stock Detail page. AI Ideas is the research feed. The old Feed address forwards to it. |
| AI Ideas (in Portfolio) | Candidate cases with their sources, and an "Add to watchlist" button on each, for the approval devices. The tap only records the stock. From the next evening's run its prices are fetched, and the strategies that opt in to the watchlist run their rules over it. Any buy they make is risk-checked and waits for approval like any other. While a sector limit is in force, a candidate the strategy file gives no sector cannot be added from the app; the card says how to add it in the file instead. |
| Stock Detail (from Portfolio) | One page for each held or watched stock: the latest checked close and the day's change, a price chart over a week, a month, three months or a year with your average cost and the rules' stop marked, your position, each strategy's hold, add or trim suggestion with its reason, and the latest AI note in a card of its own marked as not trading. The chart is drawn on the NAS as an image of the stored closes, so the page needs no script. |
| Strategies (from Portfolio) | Every strategy side by side, from the book values recorded after each evening run: a chart of each strategy's change in value over a month, three months, a year or all of it, each line ending in its name and drawn with its own stroke pattern, then a card for each with its value, its return over the range and since its first value, its worst drop from a peak, holdings out of its `max_holdings`, orders filled and win rate. A paused strategy carries a Paused tag; the unassigned book sits beneath. Portfolio's summary and Settings' paper record link here. |
| Strategy (from Strategies) | One strategy's book: its value over a chart of its recorded values, the same figures, its holdings as Portfolio lists them, its limits in force and its ten newest orders. My Stocks can also be narrowed to one strategy's book with a filter over its rows. |
| Activity | Every order and every scheduled job's run, by trading day, newest first, with All, Orders and Jobs filters. Each order opens to its full state history and fills. The old Orders address forwards here. |
| Settings | The limits (read-only, with a Tighten action), the mode, and the paper record. |

You are notified on your phone when buys are waiting and when trading halts. Notifications are web push messages to the installed app, which both iPhone and Android support for home-screen web apps. A push message travels through the phone maker's push service, encrypted, so it carries only a short alert ("2 buys waiting", "Trading halted") and never amounts, holdings or reasons; tapping it opens the app over the tailnet. The notification channel sits behind a small interface, so another can be added later.

#### Who may call the app

The container's port is published on the NAS host's loopback address only, so every request arrives through Tailscale Serve. Serve adds the calling tailnet user's login to each request, and sherwood accepts only the login set in its settings file. Every action that changes anything is a form POST with an anti-forgery token, and reading a page never changes anything. Approving a buy and resetting the stop switch can additionally be limited to approval devices, named by their tailnet addresses in the settings file, so that by default only your phone can approve. Serve forwards the caller's tailnet address but no device name, which is why a device is named by its address.

#### Storage and migrations

The database schema is managed by numbered SQL migrations from the first commit. They run forward-only at start, inside a transaction, and a failed migration stops the container from starting. SQLite runs in write-ahead mode with one writer, the app itself. A nightly online backup copies the database to the NAS's backup share, and the backup is checked by opening it and counting rows.

## Alternatives Considered

**Build the v2 design as written.** The v2 design aimed at the whole S&P 500 on streaming data, crypto, Postgres and an in-app AI chat. That is far more than a 20-stock portfolio needs, and you decided to rewrite from scratch at a smaller size. This design keeps the v2 parts that guard money (decimals, the order state machine, the mandatory risk check, deterministic scheduling, migrations from the first commit, the AI's distance from the broker) and leaves the rest.

**One language for everything.** An all-Python build would use the unofficial Robinhood library directly. An all-Go build would have to re-implement and maintain Robinhood's login and second-factor flow by hand, which is the most fragile part of the whole tool. Sherwood uses Go for the application, as v1 and the v2 design did, because Go makes a small, self-contained server with strong typing around money and orders. It uses Python only for the broker calls, where the maintained library lives. Keeping Python to a small helper behind a socket also keeps the broker secrets in one process the rest of the application cannot read.

**A native phone app.** A native iPhone or Android app would need an app-store build, signing and a separate codebase. An installed web app gives a home-screen icon, a full-screen view and push notifications from the same server that runs everything else.

**Postgres instead of SQLite.** Postgres adds a second container, a second password and a second thing to back up. One process writes a few hundred rows a day, which SQLite handles easily, and a single file is simple to back up and restore.

**A broker with an official API.** Alpaca, Schwab and Interactive Brokers all have official trading APIs, and Alpaca has a practice account. You chose to trade in your existing Robinhood account, knowing the risks. The swappable adapter is the answer to those risks: moving to an official broker later means writing one adapter and changing one setting.

**Watching stops in the app instead of resting them at the broker.** The app could watch prices and send a sell when a stop is reached. With free end-of-day prices it would act a day late, and it would not act at all while the NAS was down. A resting stop order at the broker acts during the day and needs nothing from sherwood.

**Running the AI in the container on the NAS.** The v2 design mounted the Claude login into the container. You chose to run the research on the Mac, as other AI jobs already do, which keeps the Claude login off the NAS and keeps the AI physically away from the broker secrets.

**Letting the AI post to the app directly.** The research session could call the NAS itself. Splitting it so that Claude only writes a file, and a plain script uploads it with a feed-only token, means a confused or manipulated AI session has no way to reach anything but the feed.

**Letting AI candidates enter the rules automatically.** The rules could evaluate every candidate in the feed. Requiring your tap to add a candidate to the watchlist keeps a human between what the AI suggests and what the rules may buy.

## Dependencies

| Dependency | What sherwood needs from it | Risk |
|---|---|---|
| Unofficial Robinhood client library (Python) | Login, second factor, orders, holdings, cash, used only by the broker helper | High. It can break without warning, and Robinhood may object to automated access. Pinned to one reviewed version behind the adapter. |
| Go toolchain and a few Go libraries | A decimal type, a pure-Go SQLite driver, HTTP routing and web push | Low. Mature libraries, locked by checksum. |
| Python runtime in the container | Running the broker helper | Low. Only the helper uses it. |
| Web push on the phone | Notifications to the installed app | Low. Supported for home-screen web apps on current iPhone and Android. |
| Tailscale and Tailscale Serve on the NAS host | HTTPS on the tailnet and the caller's identity | Low. Already in use for the NAS's other apps. |
| Docker on Unraid | Running the container | Low. Already in use. |
| Free end-of-day price sources (two) | Daily prices and a cross-check | Medium. Free sources change terms and have gaps; the cross-check and fail-closed rule contain the damage. |
| Company filings and public news feeds | Material for the research job | Low. Read only on the Mac. |
| Claude CLI under your subscription, on the Mac | The research job and the setup skill | Medium. When the login lapses, the feed goes stale until you log in again; trading carries on. |
| An exchange holiday calendar | Trading days, holidays and half days | Low. Kept as a table in the repo and checked each year against the exchange's published schedule. |
| A sector source (SEC industry codes) | The optional sector limit | Low. |

## Migrations

There is no data to migrate. v1 stays in `v1/` as reference, and the rewrite starts with an empty database. Your existing holdings enter through a read-only import from the broker, before any strategy runs.

The database is managed by numbered migrations from the first commit, as described in Detailed Design. Rollback of a migration is a restore of the nightly backup taken before it, together with the previous container image.

When this design lands, the unmerged branch that holds the v2 design is closed and the v2 design is marked replaced. The link to the v2 design points at a fixed commit, and the v1 audit has been copied to [`docs/retros/v1-tech-debt.md`](../../docs/retros/v1-tech-debt.md) on `main`.

The repo now has one developer, so the note in `AGENTS.md` that kept Codex in its list of tools for a second developer is dropped in the same change as this design.

## Technical Debt & Risks

- **The unofficial broker route can break or be blocked.** Robinhood can change its private API at any time, and it may restrict an account it sees being automated. Sherwood halts on any broker error, and resting stops at the broker keep protecting holdings while it is halted. *Re-audit when* the route breaks for the first time, when Robinhood changes its terms on automated access, or when a broker with an official API becomes acceptable to you.
- **Second-factor logins expire.** When the broker session lapses, trading halts until you log in again on the NAS. *Re-audit if* it lapses more than once a month.
- **Paper fills are approximate.** The paper broker fills against daily open, high, low and close, so it cannot see the order of moves within a day, and real fills will differ. *Re-audit after* the first month of live trading, by comparing live fills with what the paper broker would have done.
- **A stop order can fill below its stop.** When a stock opens far below its stop, the stop fills at the open. The per-stock limit bounds how much one gap can cost. *Re-audit after* any stop fills more than a few percent below its stop.
- **Free price data has errors and gaps.** Two sources and fail-closed handling contain them, but a shared upstream error would pass the cross-check. *Re-audit when* a price error reaches a signal.
- **The AI feed can be wrong.** It can misread news or cite weak sources. Its items need sources, and it never trades, but a convincing wrong case could still sway your approvals. *Re-audit after* three months of feed history, by checking how candidates did against their cases.
- **The feed depends on the Mac being awake.** When it sleeps, the feed goes stale. *Re-audit if* stale feeds become common.
- **One NAS, one database file.** A disk failure or a corrupted file loses recent history. The nightly checked backup bounds the loss to a day, and the broker remains the record for holdings and orders. *Re-audit when* the NAS backup design changes.
- **Approval fatigue.** Tapping approve on every buy can become a reflex. One tap per order and a visible risk verdict on each card help. *Re-audit if* buys are routinely approved within seconds of appearing.
- **The link to the v2 design points at a commit on a branch that will be deleted.** GitHub may eventually drop commits no branch holds, and the link would then break. The v1 audit is safe, because it is now kept in `docs/retros/` on `main`. *Re-audit when* the branch is retired, if the v2 design is still worth reading.

## Quality Attributes

### Security

The threat model has three parts: someone reaching the app who should not, a broker secret leaking, and the AI being turned against you through what it reads.

**Reaching the app.** The app exists only on the tailnet, through Tailscale Serve, with nothing open on the router and no Tailscale Funnel. The container's port is bound to the host's loopback address, so Serve is the only way in, and Serve's identity header can therefore be trusted. Sherwood accepts one tailnet login, every change is a POST with an anti-forgery token, and approvals and stop-switch resets can be limited to approval devices named by their tailnet addresses.

**Broker secrets.** **The broker login, its second-factor setup and its session token live only in the owner-only broker settings file in the container's application-data folder on the NAS, and only the broker helper reads it.** They are never in the repo, the vault, a log or a test fixture. You enter them yourself through the helper's login command; no agent sees them. The Go application holds no broker secrets at all, so a bug in the web-facing code cannot reveal them. The logger writes only named fields, and the settings values are wrapped in a type whose text form is a mask, so printing one by mistake prints the mask. Test fixtures for the Robinhood adapter are written by hand from the library's documented shapes, never captured from a real account, and a CI check scans the repo for credential-shaped strings. The repo ships an example settings file with placeholders, and the real file's name is in `.gitignore`. The feed token is a separate secret with power only to read the research export and upload a feed.

**The AI.** The AI reads untrusted web pages, which can carry text written to steer it. Its session has no shell and no tool that can reach the NAS, its output is a file a plain script validates against a schema, and the NAS shows all feed text as escaped plain text. The worst a manipulated session can do is write a bad feed item, and a feed item cannot become an order without your watchlist tap, a rule's signal and your approval.

**Supply chain.** Go modules are locked by checksum, the broker helper's Python dependencies are locked with hashes, the unofficial broker library is pinned to one reviewed version and every upgrade of it is read before it is taken, the container's base image is pinned by digest, and GitHub Actions are pinned by commit.

### Reliability

**Sherwood fails closed: when anything is uncertain, it stops trading and keeps protecting.** A broker error, an order in `unknown`, a reconciliation difference, a price disagreement or missing prices all stop new trading, while resting protective stops at the broker keep working. A restart resumes from the database, and the deterministic jobs catch up without sending a buy into the wrong session. The Mac being asleep only makes the feed stale.

### Data Integrity

Money is decimal end to end and stored as text. The order-history table is append-only, and an order's state can be rebuilt from it. The idempotency key has a unique constraint. Holdings are derived from fills and reconciled against the broker twice a day, and the broker is treated as the record when they differ, after you review it. Migrations are numbered from the first commit and run in a transaction. The nightly backup is checked by opening it.

### Privacy

Your holdings, balances, orders, strategies and limits stay on the NAS. The research export sent to the Mac carries symbols, prices and signals, with no balances, share counts or account details, and the research job sends those symbols to Claude under your subscription. Nothing personal goes into the public repo: strategies are generated per install and live in the NAS's configuration, and the repo's examples use placeholder values.

### Abuse

The one realistic abuse path is prompt injection through news pages read by the research job, covered under Security. The app is reachable only by your tailnet login, so there is no public surface to rate-limit.

### Accessibility

The phone app is designed for one-handed phone use: large tap targets, high contrast in light and dark themes, readable text sizes, and clear words on every button (Approve, Decline, Stop all trading). Destructive actions ask for a second confirmation. The paper or live banner never relies on colour alone.

### Testability

The broker, the price sources, the clock and the notifier are interfaces, and each has a fake used in tests; no test touches the network or a real account. The rules are pure functions tested with tables of prices and expected signals. The risk check has a passing and a refusing test for every limit. The state machine has a test for every allowed transition and for refusal of an illegal one. One test runs the signal job twice for the same day and finds a single order; another makes the fake broker fail and finds trading halted and no retry sent. The import boundary between the feed and the execution layer is checked by a test. A contract test runs the Go client against the broker helper with the helper's library replaced by a fake, so the socket messages are checked on both sides without touching Robinhood. The back-tester gives the same result on every run of the same inputs.

### Compliance

Robinhood's customer agreement may not allow automated access through its private API, and you have accepted that risk. The tool does no day trading, which keeps it clear of the pattern-day-trader rule, and the risk check refuses a same-day buy and sell. Trades are recorded with their dates, prices and fees for tax reporting; wash sales are noted in Activity's order list but not prevented. Nothing sherwood shows is financial advice; the rules are yours to approve, and the AI's cases are for your judgment.

## Project management

### Work estimates

| Stage | What it delivers | Size |
|---|---|---|
| Skeleton | The container with the Go application and the broker helper, the database with its first migrations, the installable phone app over Tailscale Serve, the settings and strategy files, and a read-only holdings import. | M |
| Prices and rules | The price sources and cross-check, the rule library, the setup skill, the deterministic scheduler and the back-tester. | L |
| Research feed | The research export, the research skill and job on the Mac, feed upload and the Feed view. | M |
| Paper trading | The order state machine, the risk check, the paper broker, approvals, the stop switch, automatic halts, notifications and reconciliation. | L |
| Live trading | The Robinhood adapter, the login command, resting stops, and the switch to live mode with a small amount. | M |

The build plan is written only after this design is approved.

### Documentation Plan

| Page | Kind |
|---|---|
| `wiki/designs/sherwood.md` (this design) | Design |
| `wiki/Home.md` | Landing page |
| Install sherwood on the NAS | How-to |
| Log in to the broker on the NAS | How-to |
| Generate your strategies with the setup skill | How-to |
| Set up the nightly research job on the Mac | How-to |
| Strategy file and settings file reference | Reference |
| Rule library reference | Reference |
| Order states and risk checks reference | Reference |
| Halts, resets, reconciliation and restoring a backup | Operational runbook |

### Launch Plans

Sherwood launches in paper mode. It moves to live mode only when the paper record has held up for a minimum number of weeks set in the strategy file, and only by your decision on the phone app. Live trading starts with a small amount, held by the per-order and per-stock limits, and grows only when you loosen those limits at the NAS.

## Operations

### Monitoring and Alerting

Home shows any halt with its cause and the stop switch, what waits for approval, the portfolio's value, the next scheduled job and the last after-close run; the header names the mode on every page, and Activity's Jobs list shows every job's runs. You get a phone notification when buys are waiting, when trading halts for any reason, when a scheduled job fails or does not run, when the broker session needs a new login, and when the nightly backup fails its check. A stale feed shows as a quiet note on the research feed page rather than an alert, because trading does not depend on it.

### Logging Plan

Sherwood writes structured JSON logs of named fields to the container's log and to a rotating file in its application-data folder, kept for 90 days. Every job run, signal, order state change, risk decision, halt, reset and limit change is logged with its order key and reason. Broker secrets, tokens and request headers are never logged. The database's order-history and halt tables are the audit record and are kept for good.

### Rollback Strategy

The container image is versioned, and rolling back means pinning the previous image and restarting. A rollback across a migration means restoring the backup taken before that migration. The fastest way out of any trading problem is the stop switch, which halts trading without a deploy. Orders already filled at the broker cannot be rolled back; they are undone, if at all, by new trades you approve.

## Document History

| Date | Change | Status |
|---|---|---|
| 2026-11-15 | Initial draft written from the 2026-11-15 rewrite brief, carrying over the v2 design's foundations and the v1 audit's constraints. The owner's first review the same day settled the open calls: Go for the application with Python only for the broker calls, an installable web app on the phone, SQLite, and the remaining calls (resting stops at the broker, the stop switch keeping them, non-protective sells waiting for approval, watchlist taps, approval devices) as written. The v1 audit was copied to `docs/retros/` on `main`. The owner then approved the design as final. It was translated into six parts (foundations, phone-app, prices-and-rules, paper-trading, research-feed, live-trading) in `wiki/designs/sherwood/parts/` and sequenced into plans: foundations is active at `.harness/PLAN.md`, and the other five are queued in `.harness/designs/sherwood/queued-plans/`. | final |
| 2026-11-16 | Prices-and-rules task 1 chose the two free end-of-day price sources. **Tiingo** is the primary: an official, documented API on a free plan that needs a free token, licensed for internal and personal use (no redistribution, which sherwood does not do), limited to 50 requests an hour and 1,000 a day, which covers one request per held or watched stock each day. It gives raw open, high, low, close and volume with each date's split factor, so sherwood applies split adjustment itself; Tiingo's own adjusted columns also adjust for dividends, which the rules do not want. **Stooq** is the cross-check: its daily CSV download, which since early 2026 needs a free API key (issued on its site) and has a daily request limit. Its history is adjusted by Stooq, so only the trading date's own bar is compared, where every adjustment basis agrees. Massive (formerly Polygon.io) was set aside because its free plan publishes a day's bars only after midnight Eastern, too late for the 16:30 job; Alpha Vantage's free plan is too small (25 requests a day) and no longer offers adjusted daily bars; Yahoo has no sanctioned API. Both keys are `secret.Secret` settings (`prices.tiingo_token`, `prices.stooq_api_key`). Fail-closed rules as built: a day is usable only when both sources give that date's bar for every held and watched stock; a stock whose open, high, low or close differ by more than `price_cross_check_tolerance` (as a share of the primary's value) is excluded that day, and a held one is flagged for a halt. Migration 0002 adds `price_bars`, `price_days`, `price_checks` and the `usable_bars` view. | final |
| 2026-11-16 | Phone-app task 1 named approval devices by their tailnet addresses (IPv4 in 100.64.0.0/10 or IPv6 in `fd7a:115c:a1e0::/48`) rather than by device name, because Tailscale Serve forwards the caller's address and no device name; "Who may call the app" and Security now say so. A name would have needed a lookup against the tailnet at request time, which adds a moving part and a network call to every approval. *Re-audit if* Serve starts forwarding a device identity. | final |
| 2026-11-18 | Paper-trading task 2 found that applying the largest order value to protective sells would leave a holding that has grown past that value with no stop at all. The owner decided that protective sells skip the order-value check, as they already skip the daily loss limit, the order count and the stop switch; the shares-held check bounds them. Splitting the stop into several smaller orders was rejected, because every trailing move would then have to keep several resting orders in step. Re-audit if the live broker refuses stop orders above some size. | final |
| 2026-11-20 | Research-feed task 2 takes an uploaded feed in when it arrives instead of by a job every 15 minutes, and builds the research export on request instead of publishing it from the 16:30 job; the schedule table now says so. `POST /feed/upload` checks the file against an export built at that moment and stores the upload and its kept items in one transaction, then answers with what it kept and dropped, so the Mac's script learns the result straight away. Both routes pass the Serve login check as the owner, then need the feed token as a bearer token in place of a session and an anti-forgery token. A staging table and an intake job were rejected: they add a table, a job and a second failure point, and the script would only learn about a refused file from the next morning's Feed view. *Re-audit if* uploads become large or slow enough to hold the single database writer for long, or a second machine caller appears. | final |
| 2026-11-21 | Research-feed task 5 carries out the owner's 2026-11-20 decision: a stock added to the watchlist from the feed is run through the rules of every strategy that opts in to the watchlist. A strategy opts in with `include_watchlist: true` in the strategy file, and its rules then cover the watchlist in force as well as its own stocks; a strategy that does not opt in never signals on an added stock. The tap records the stock as a `watchlist.add` row in `settings_changes` (source phone) rather than in a new table, so additions reset when the strategy file's hash changes, exactly as the limits' tightenings do, and they show in Settings' recent changes. One reader (`limits.Watchlist`) gives the watchlist in force to the proposal, the approval re-check, the 09:35 send, the after-close price fetch and the research export. The tap is limited to the approval devices, because adding a stock widens what the rules may propose and what the risk check counts as watched. The tap itself creates no order and no signal; any buy goes through the proposal, the risk check and your approval like every other. While a sector limit is in force, a stock with no sector in the strategy file is refused, because the risk check could not measure a buy of it. Not taken: running every added stock through every strategy, which would let a feed candidate reach strategies written for other stocks, and putting additions in the file, which would mean the app writing the operator's file. Re-audit if the operator wants additions to survive a file change, or wants a sector given from the app. | final |
| 2026-11-21 | Live-trading task 4 settles how the live-mode gate works (Broker adapters). All three conditions are checked when sherwood starts, so a confirmation takes effect at the next restart; building the adapter in the middle of a running day would have meant registering jobs on a running scheduler, for no gain over a deliberate restart. The confirmation is a `live.confirmed` row in `settings_changes` naming the strategy file's hash, and the mode is recorded there too (`mode`, from the NAS) whenever it changes. A confirmation holds only while it is newer than both, so a new strategy file or a change of mode lapses it. Keeping it across those changes was rejected: a new file can loosen a limit, and going back to paper and then live again is a new decision, so both should be confirmed afresh. The paper period runs from the paper record's first reading to the start of the current live stretch, so weeks spent in live mode with the gate shut do not count. Re-audit if the operator finds the re-confirmation after every strategy-file edit a burden. | Accepted |
| 2026-11-21 | Live-trading task 4 settles four gaps the earlier tasks left, each failing closed. **Live fills reach the records:** every fill a send or a lookup records also writes the holdings and cash after it, as a snapshot with source `fills` (the paper settlement's own rules, now shared as `holdings.Book`), so reconciliation compares like with like. Importing from the broker after each fill was rejected, because it would copy the broker's figures over sherwood's and leave nothing to reconcile. **The full reconciliation settles gone orders:** like the 15-minute check, it looks up once every order sherwood has open that the broker no longer lists, before it compares. **A fill at place time** is recorded at the broker's price instead of halting as `unknown_order`; a fill that cannot be recorded without a guess still goes to `unknown` and halts. **A lost stop:** a resting stop that the broker cancelled or expired is a reconciliation difference, so trading halts and you are told. The next 09:35 send places a new stop, even while halted, at a price never below the lost one. Re-placing it from the check itself was rejected, because that would be a second send path. The cash snapshot keeps the broker's `cash` field, not buying power, until the operator compares it with the app; re-audit if the first live reconciliation shows a cash difference. | Accepted |
| 2026-11-22 | A follow-up to live trading closes the one gap the live runbook found: a partial fill that grows halted at every check, because the broker gives one average price for the whole order and nothing could settle the order. It is now recorded by hand: `sherwood settle-order ORDER -filled TOTAL -price P`, run on the NAS after reading the new shares' price in the broker's app. It records the fill through `orders.RecordFill` (actor operator) and the holdings and cash through `holdings.Book`, in one transaction, and refuses, writing nothing, an unknown order, a state that can't take a fill, a total at or below what is recorded or above the order, a zero or sub-cent price, a limit buy above its limit, and a sell the holdings can't take. It calls no broker and resets no halt; the next check settles the rest. Recording the increment at a price derived from the averages, (new average × new total − recorded value) ÷ new shares, was rejected: the broker's average is rounded to the cent, so the derived price can be off by up to half a cent times the total ÷ the new shares (fifty cents a share for one new share on a 100-share order), the cash would then differ from the broker's and halt anyway, and an automatic guess is what the fail-closed rule forbids. No migration. Re-audit if the broker's app stops showing each execution's price. | Accepted |
| 2026-12-09 | **Twelve Data replaces Stooq as the cross-check source.** Stooq's daily CSV now sits behind a browser check: a script that asks for it gets a JavaScript proof-of-work page instead of prices, and the key page's CAPTCHA did not appear on first setup, so the cross-check never had a working key and every day was missing. Twelve Data's daily time series on its free plan (a free API key, 8 requests a minute, 800 a day, personal use) answers plain JSON with the day's consolidated bar right after the close; its bars matched Stooq's to the cent on the days compared. The key goes in the `Authorization` header, never the URL. The source spaces its requests 8 seconds apart, so a day with 40 stocks takes about five minutes; Tiingo's 50-an-hour limit already caps the stock count lower than Twelve Data's daily one. Only the trading date's bar is compared, as before, so Twelve Data's own split adjustment never matters. The setting is `prices.twelvedata_api_key`; a leftover `prices.stooq_api_key` stops start-up with a message saying what to do, rather than an unknown-field error. *Why not another source:* Financial Modeling Prep's free plan limits its daily history to a fixed list of symbols; Alpha Vantage (25 a day) and Massive (bars after midnight) were already set aside on 2026-11-16. No migration: stored bars keep the source name they were fetched under. *Re-audit* if Twelve Data's free plan drops US daily bars, lowers its limits below one request per held and watched stock a day, or starts asking for commercial terms for personal use. | Accepted |
| 2026-12-10 | **The phone app has five tabs.** Phone-app redesign tasks 002 and 003 replace the six text tabs with five icon tabs: Home, Approve, Portfolio, Activity and Settings. Activity lists orders and job runs by trading day and takes over the Orders view, whose address now forwards to it; the research feed stays a page and is reached from Portfolio. The Approve tab carries a count of waiting buys, and every page's header names the mode in a PAPER or LIVE pill. *Why not keep Feed and Orders as tabs:* six text tabs read as a menu, not a map, on a phone, and Orders and the job log answer the same question ("what happened?"). *Re-audit if* the owner finds themself opening the feed daily, which would argue for a tab again. | accepted |
| 2026-12-10 | **Today becomes Home.** Phone-app redesign task 004 turns the first page from a job log into an answer to three questions: is anything wrong or waiting, what is the portfolio worth, and what happens next. It reads the Portfolio view's own data and the scheduler's next run (exported for it), and the every-job list moves to Activity. The stop switch stays one tap away through a Stop link in the heading, at the top when on and compact at the bottom when off. *Why not keep the job list on Home:* on a calm day it pushed what needs you below the fold. *Re-audit if* a failed job goes unnoticed because only the after-close run shows on Home. | accepted |
| 2026-12-11 | **Charts draw the rules' own history.** Phone-app task 005 adds Stock Detail, whose price chart draws the primary source's stored daily closes ending at the stock's latest usable close, the same history the rules look back on; a line under the chart says only the latest close is cross-checked. *Why not draw usable bars only:* the cross-check compares one day at a time, so usable bars reach back only as far as sherwood has run (two days at the first deploy), and the charts would stay empty for weeks while the rules already act on the longer history. *Re-audit if* the cross-check source starts supplying history, or a chart is ever used to value anything. |
| 2026-12-11 | **The research feed moves into Portfolio.** Phone-app task 006 makes Portfolio two segments: My Stocks, one row per holding and per watched stock with a sparkline of its last 30 stored closes, and AI Ideas, the old Feed view. Each holding's detail (shares, cost, held since, the rules' suggestions and its AI note) moves to its Stock Detail page, and Portfolio keeps one tappable row. Today's change shows only when every holding has a close for the trading day before its latest; a partial figure would mislead. Keeping the Feed view as its own page under Portfolio was rejected: it left the watchlist with no page of its own and the feed one tap further away. Re-audit if the watchlist grows past what one screen of rows holds. |
| 2026-12-12 | **Each strategy keeps its own book.** Multi-strategy task 007 adds per-strategy books inside the one broker account (migration 0009: `book_holdings` and `book_cash`, attached to the account-wide snapshots, with everything recorded so far in the reserved `unassigned` book). Fills are booked to `orders.strategy`; rules, trims, exits and the risk check's cash rule read the strategy's own book; the 09:35 send keeps one resting stop per book and stock, under the book's strategy name, and works shrinking stops before growing ones. A stop placed before the books existed passes its price to the unassigned book's new stop, so no stop moves down. Starting cash is `portfolio_share` × the account value at the first run that can value it, set once; `sherwood assign-holding` and `sherwood rebalance-books` move shares and cash on the NAS, recorded in `settings_changes` as `books.<strategy>.*`. A move writes the books again as a new revision of the newest snapshot, because snapshot sources are only import, fills and reconcile. *Why not separate broker accounts:* one account is what the owner has, and per-strategy records give the same comparison without a second login. *Why not a fake snapshot per move:* it would put moves that change no total into the reconciled record. *Re-audit if* a catch-up run for a past date ever needs the books as they were then: it reads its snapshot's newest revision. | accepted |
| 2026-12-12 | **Each strategy has its own limits.** Multi-strategy task 008 raises the ceiling from 20 holdings in the portfolio to up to 10 strategies, each with at most 50 holdings in its own book (500 in the account; migration 0010 rebuilds `holding_snapshots` to carry it). A strategy's `limits` block sets its own `max_holdings` (required), and may set `max_order_value`, `max_stock_share`, `max_orders_per_day` and `max_loss_from_peak`; the rest come from the top level. A portfolio-wide `max_holdings` is refused with a message saying to move it. The risk check measures a stock's share against the strategy's book, counts the strategy's own orders and holdings, and adds a buy-only "Strategy not paused" check; the daily loss limit, sector share, account cash, watchlist, limit price, same-day, stop switch and market checks stay portfolio-wide. A strategy pauses past its `max_loss_from_peak` (migration 0011: `book_peaks`, `strategy_pauses`), and only you resume it, with a reason. One strategy's limits can be tightened from Settings, recorded as `strategies.<name>.<limit>`; a top-level tightening caps every strategy, even one that sets its own value. *Why not portfolio-wide limits only:* a strategy at its cap would block the others. *Why not let a strategy's own value escape a top-level tightening:* a tightening from the phone is an emergency brake and must reach every order. *Re-audit if* the owner wants per-strategy sector limits or stop switches, both left out on purpose. | accepted |
| 2026-12-13 | **Strategies are compared by their recorded values.** Multi-strategy task 009 records each book's value after every run (migration 0012: `book_values`, one row per book per run, with its cash, holdings value, highest value so far, or the reason it was not valued when a holding has no checked close), and each sell fill's average cost per share (migration 0013: `fills.cost`, blended across the strategy's own and the unassigned shares the sell takes). The Strategies page reads them: returns are simple changes from a book's first value in range, worst drop is measured from the recorded highs, and the win rate counts sell orders whose fills sold above what their shares cost. *Why not value books on demand from fills and closes:* replaying every fill against old closes on each page view costs more, and a recorded value is exactly what the evening run saw, skipped days included. *Why not time-weighted returns yet:* cash moved by rebalance-books and shares moved by assign-holding count as gains or losses, which the page says; a flow-adjusted return can read the books' settings history later. *Re-audit when* a book's money moves often enough that the simple return misleads, or sells recorded before 0013 matter to the win rate. |
| 2026-12-14 | **Paper trading can start without the broker.** Task 015 adds `sherwood paper-deposit AMOUNT`, which records the holdings unchanged and the cash raised by AMOUNT as a new reading with source `paper` (migration 0014 rebuilds `holding_snapshots` and `cash_snapshots` to allow it), so the books carry over and the deposit lands in the unassigned book. It runs only in paper mode and only while no reading came from the broker (import or reconcile). The live-mode gate gains a fourth condition: no paper deposit newer than the newest broker cash reading, so paper money can never be traded live; fills after a deposit don't clear it, only an import does. *Why not a starting cash setting:* a reading in the record keeps the paper weeks, the books and Portfolio working from one source of truth, and the setting would have to be reconciled against fills. *Why not allow a deposit on top of an import:* it would mix paper money with the broker's real figures. *Re-audit when* going live from a paper-deposit account: the first import must replace books that hold paper shares, which `holdings.Record` refuses when the import holds less than the strategies own. | accepted |
| 2026-12-13 | **Each strategy is given dollars, and every limit is measured against its book.** Multi-strategy task 013: the operator holds hand-managed stocks in the same account, so the account is no yardstick. A strategy's `capital` (dollars) replaces `portfolio_share`, which is refused with a message naming `capital`. The after-close run gives a never-funded strategy its whole capital from the unassigned cash, or nothing and a log line when the cash is short, retrying each run; start-up never refuses for it. `sherwood rebalance-books` becomes `sherwood fund-books`, which moves only the difference between the file's capital and the capital given so far (`books.<strategy>.capital` rows; the old `starting_cash` and `cash` rows still read). `daily_loss_limit` and `max_sector_share` become per-strategy limits with the top level as default, tightenable per strategy from Settings. Daily loss is measured close to close on the strategy's current shares, and reaching it refuses that strategy's buys and ordinary sells for the next session while its stops still go. The 15-minute account-wide daily loss halt is retired, and its job name `daily-loss-check` is never reused. *Why not keep a share of the account:* the account's value includes stocks no strategy owns, so a share of it moves with hand trades. *Why not measure the day's loss intraday:* the broker reports only the whole account's value, so a per-strategy loss is measurable only from stored closes. *Why not top up a book that lost:* the capital is what the strategy was given; its record is the comparison. *Re-audit if* the broker ever reports intraday values per position, which would allow an intraday per-strategy loss check. | accepted |
| 2026-12-14 | **A strategy can hold stocks, ETFs and bond ETFs.** Multi-strategy task 010 adds `asset_classes:` to the strategy file, mapping a symbol to `stock` (the default), `etf` or `bond_etf`; an unknown class is refused at start. An ETF or bond ETF with no entry in `sectors` counts under its class name for the sector limit. Rules, the risk check, the paper broker and the back-test treat every class the same way; the class shows as a tag in Portfolio, Stock Detail and the strategy page, and as `class` in the research export. *Why not look classes up from a data source:* sherwood has no free source for it, and the file already names each symbol's sector by hand. *Why not individual bonds:* they don't trade like stocks, and bond ETFs cover the need. *Re-audit when* a class needs different trading behaviour, such as crypto (task 012). | accepted |
| 2026-12-14 | **Each strategy can run and send on its own hours.** Task 011 adds `runs:` (one to six HH:MM times, US Eastern) and `days:` (`trading_days`, the default; `every_day` is refused for stocks and left for task 012's crypto) to a strategy. The market hours are one table in the clock package: the 23/5 stock session (Sunday 21:00 ET open, daily pause 20:00 to 21:00, Friday 20:00 close) and the regular 09:30 to 16:00 session, with holidays and half days applied, cited from the SEC's approval of Nasdaq's 23/5 rule, Nasdaq's 23/5 page and the broker's 24-hour-market page. Each run time is a scheduler job; an overnight run is held the evening before its trading date. At a run, Tiingo's 24x5 snapshot and Twelve Data's one-minute quote each give a current price (migration 0015 adds `run_prices`); a disagreement means no signals, and a halt on a held stock. Rules read the daily bars plus the run's price. An approved order goes out at the strategy's next run as a limit order (migration 0015 adds `orders.send_at` and the `limit_sell` type), marked extended-hours outside the regular session, and expires at the run after; the paper broker fills it against that run's price. The risk check's market-open rule reads the hours table for these orders; resting stops go at any time. *Why not one send time for every strategy:* a strategy written for the evening session would wait for the next morning and trade on a stale price. *Why not market orders at a run:* the broker takes only limit orders outside the regular session, and every order here stays limit or stop. *Why not the broker's Sunday 20:00 open:* the exchanges open the week at 21:00, and the narrower window is the one both agree on. *Re-audit when* Twelve Data's free plan gains pre- and post-market prices (out-of-session runs today find its price stale and make no signals), when the exchanges change the 23/5 hours, or when crypto (task 012) adds a market open every day. | accepted |
| 2026-12-14 | **A strategy can trade crypto, on its own runs, on paper.** Task 012 accepts `CRYPTO:<COIN>` symbols in a strategy's `stocks:` from an allowed list in the code (BTC and ETH, each with its quantity and price increments), with class `crypto` implied. A strategy holding a coin must set `runs:`, and one holding only coins may set `days: every_day`; the hours table lists crypto as always open. Both sources price each allowed coin at a run through task 011's run-price interface, so the cross-check and its halt are unchanged, and the crypto-close job at 20:15 ET every day stores each coin's daily bar for the UTC day (migration 0016 widens the symbol and quantity columns to eight places, adds `fills.fee` and the `crypto_checks` table). A coin has no resting stop: each run checks the stop rules against the run's checked price and sends a protective limit sell at once, without approval. The broker interface gains crypto place, cancel and look-up calls, made by the helper through the pinned library (robin-stocks 3.4.0). Paper fills and the back-test charge each coin fill from the broker's crypto fee schedule, in a table in the code, at the tier of the strategy's own trailing 30-day volume; the back-test replays coins on UTC daily closes every day, or at the strategy's runs on intraday bars that `fetch-bars -crypto-interval` fetches. `paper_only: true` keeps a strategy on the paper broker in live mode, and live mode refuses a coin-holding strategy without it. The daily-loss limit stays a per-strategy refusal, as the 2026-12-13 amendment made it, not an account halt. *Why not a crypto exchange's own API:* the account is at the existing broker, and a second broker doubles the login and reconciliation surface. *Why not a resting stop at the broker:* a run-checked stop is one path that paper and live share, needs no stop order type in the helper's crypto calls, and acts at the strategy's own runs, the only times a coin is priced. *Why not trade crypto live now:* the paper record must show the strategy holds up after fees first; a 5-year test lost heavily at the broker's fee for this volume. *Re-audit when* the operator wants crypto live, when either free source drops a listed coin or its around-the-clock coverage, or when the broker changes its crypto fee schedule. | accepted |
