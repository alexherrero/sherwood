# Plan: hand orders and Propose now

Status: done
Branch: hand-orders
Target: v2.10.0, deployed to the NAS before Monday 2026-12-21 09:35 ET

## Brief

Today only a strategy's rules make orders. You want to direct a strategy yourself: place a single buy or sell for it from the phone app, and turn the latest recorded signals into orders on demand. That covers the case where the after-close run made no orders, such as a strategy added after Friday's run. The answers you gave (2026-12-20):

- Three actions: buy by hand, sell by hand, and Propose now.
- A hand order passes every risk check, the daily order cap included.
- Placing a hand order from an approval device approves it.
- Both work in paper and live mode.

## Tasks

### Task 1: hand orders in the order model and the web layer

Status: [x] — `orders.New.Hand` + `HandKey`; `internal/web/handorders.go` places a buy (dollars or shares, limit = latest checked close + buy_limit_margin, add when held) or a sell (trim for part, sell for all) for today's session before 09:35 ET, else the next; one write tx: create (operator) → risk check on the approval snapshot → awaiting_approval (risk) → approved (operator), or blocked. Scheduled strategies, coins and bad symbols are refused with nothing recorded. Tests cover each path, the real cap (4th order blocked), double post, session choice and the device gate.

- `orders.New` gets a `Hand` field, a one-time token from the form. When it is set, `Key()` is a hand key: a SHA-256 over `["hand", strategy, symbol, side, kind, date, token]`. A form posted twice finds its first order, and a hand order never collides with a rule's order for the same stock and day. No migration: the key column already takes any 64 hex characters.
- `internal/web/handorders.go`: `POST /strategies/{name}/order`, approval devices only.
  - **Form fields:** side (buy|sell), symbol, then dollars or shares for a buy and shares or "all" for a sell, plus the one-time token.
  - **Session:** today's session if today is a trading day and it is before 09:35 ET; otherwise the next trading day.
  - **Buy:** kind `buy`, or `add` when the book already holds the stock. Limit = latest checked close before the session × (1 + `buy_limit_margin`), rounded to the cent. Shares = dollars ÷ limit, rounded down by the fractional-shares policy, or the shares given. Refused with a plain reason when there is no checked close or it comes to zero shares.
  - **Sell:** kind `sell` for the whole of the book's holding, `trim` for part of it; sold at the open. Refused if the book holds fewer shares than asked.
  - **Refused outright:** unknown or `paper_only` strategies when they do not apply, scheduled strategies (those with `runs:`, which trade at their own runs), coins, and symbols that are not stock symbols.
  - **One write transaction:** Create (actor operator, reason "Placed by hand on the approval device X"), then the risk check on the web snapshot, the same one approval uses. On a pass: proposed → awaiting_approval (risk) → approved (operator). On a refusal: blocked (risk), with the reason shown.
  - **After the post:** redirect to the strategy page with a result notice.
- **Verify:**
  - Tests cover: a dollar buy sized and approved; a share buy; an add; a partial sell becomes a trim; a whole sell; selling more than held is refused; no close is refused; a scheduled strategy and a coin are refused; the risk refusal is blocked with its reason; the daily cap counts hand orders; a double post makes one order; it is refused from a non-approval device and after 09:35 is placed for the next session.
  - `go test ./...` and `go vet ./...` pass.

### Task 2: the strategy page's hand-order forms

Status: [x] — `strategy.html` gets a "Place an order by hand" card (approval devices, 09:35 strategies only) with buy and sell forms and a one-time token, plus a once-shown result notice.

- `strategy.html`: a "Place an order by hand" card, shown only on approval devices for strategies that trade at 09:35. It has two forms:
  - Buy: a symbol, then dollars or shares.
  - Sell: one of the book's holdings, then shares or all.

  The card says when the order goes out, that it passes the risk check and counts toward the day's cap, and that placing it approves it.
- A result notice on the page: placed, blocked (with the reason) or refused (with the reason).
- **Verify:** render tests for the card, its absence on a non-approval device and for a scheduled strategy, and each result notice.

### Task 3: Propose now

Status: [x] — `internal/web/proposenow.go`: `POST /approvals/propose` proposes from the latest signal date of a 09:35 strategy with the current holdings and cash, CatchUp false; an Approvals card names the dates; the outcome notice lists counts and skip reasons. Tests: buys proposed, second press finds them, opened session proposes none, no signals, device gate. Built first, so Monday's send could carry Friday's signals.

- `POST /approvals/propose`, approval devices only. It finds the latest trading date up to today with recorded signals, reads the current holdings and cash, and runs `proposal.Propose` with `CatchUp: false`. A run you asked for proposes buys; the guard for a session that has already opened still applies, as do the risk check and approval.
- The web server builds its own `proposal.Proposer` from the config it already has, with `notify.Nowhere`, since you are on the phone.
- The Approvals page gets a "Propose now" card. It names the signal date and the session, and gives a result notice: N waiting, N blocked, N already proposed, and the reasons for any signals that made no order.
- **Verify:**
  - Tests cover: a catch-up-like date's buys proposed for the next session; a second press finds the orders already proposed; a date whose next session has opened proposes nothing, with the reason; no signals at all; and the action refused from a non-approval device.
  - `go test ./...` passes.

### Task 4: docs, release, deploy

Status: [x] — design amendment (2026-12-20), how-to page `place-an-order-by-hand` and a Home link. An adversarial review found two defects: hand sells could add up past the book, and the one-time notice was shared across pages. Fixed by `sellsUnder`, used by hand sells and by approval (`oversold`), and by notices keyed by a random id. PR #192 merged as 872de90; CI passed on every job. Released v2.10.0. A first tag attempt landed on f8e90ab after a failed merge and was deleted within a minute. Deployed to the NAS 2026-12-20 21:24 ET (Sunday, with the operator's go) after a backup `sherwood-2026-12-20-pre-v2.10.0.db`. Approvals shows Propose now for Fri 18 Dec → Mon 21 Dec.

- `wiki/designs/sherwood.md`:
  - The overview: only the rules or you create orders, and the AI never does.
  - The "When you tap" row.
  - A state-machine note on hand orders.
  - An amendment row.
- `wiki/how-to`: a page or section on placing an order by hand and on Propose now. Runbook rows if needed.
- Release v2.10.0: PR, CI green, squash merge, tag, GitHub release.
- Deploy to the NAS: back up the DB, follow the usual steps, check the log.
- **Verify:** check-wiki strict passes; CI is green; the NAS log shows 2.10.0 started.

## Locked design calls

- **A hand order is a normal order with a hand key.** It runs through the same state machine, risk check, 09:35 send, re-check before sending and expiry. It uses no new table or migration.
- **Placing approves.** The history keeps the moves: created by the operator, awaiting_approval from the risk check, then approved by the operator. The approval reason names the device.
- **Every check applies**, the daily cap included. The cap counts approved orders, so a hand order uses up the day's allowance.
- **Scheduled strategies and coins are out of scope.** Their orders go out at their own runs with a run price. The form says so.
- **Propose now never re-runs the rules.** It proposes from the signals already recorded and treats the run as on time (`CatchUp: false`). A session that has already opened still refuses buys.
- **Paper and live alike.** A live hand order still needs the live gate open to be sent.
