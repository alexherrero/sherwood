# Progress

Append-only log. Newest entries at the bottom. Format: `<YYYY-MM-DD HH:MM> /<phase> — <one-line summary>`.

---

## compaction event — 2026-04-19T23:29:56Z
- trigger: auto
- branch: main
- The session was compacted at this point. To re-anchor on the
  in-flight task, read .harness/PLAN.md and the entries above
  this marker. The compaction summary alone is not enough.

2026-11-15 /design — Sherwood design final; translated into six parts and sequenced. Active plan: foundations (11 tasks) at .harness/PLAN.md. Queued: phone-app, prices-and-rules, paper-trading, research-feed, live-trading. Next: /work task 1.
2026-11-16 /work — foundations task 1 (Go module and repo layout) merged as #64. Root module, cmd/sherwood, internal/ stubs, Makefile, golangci-lint v2 config, .gitignore for the real settings files and local databases. Next: tasks 3, 4, 6 and 8 in parallel.
2026-11-16 /work — foundations task 4 (SQLite store and migrations) merged as #66 and task 8 (broker helper scaffold) merged as #67. Tasks 3 and 6 are open; task 2 (money) is next now that the store exists.
2026-11-16 /work — foundations task 6 (masked secrets and the logger) merged as #69. Task 3 is open; tasks 2 (money) and 5 (settings files) are ready to start.
2026-11-16 /work — foundations task 3 (clock and exchange calendar) merged as #71. Wave 2 is complete. Ready: tasks 2 (money), 5 (settings files) and 7 (scheduler).
2026-11-16 /work — foundations task 7 (scheduler) merged as #73 and task 5 (settings and strategy files) merged as #74. Task 2 (money) is open; tasks 9 (container and start-up) and 11 (reference page) are ready.
2026-11-16 /work — foundations task 2 (money types) merged as #76 and task 9 (container, Compose and start-up wiring) merged as #77. Task 11 (reference page) is open; task 10 (CI, including the first real docker build) is ready, with a small follow-up to move config's dollar limits onto money.Money.
2026-11-16 /work — foundations task 11 (settings and strategy file reference) merged as #79, and the follow-up moving the dollar limits onto money.Money merged as #81. Only task 10 (CI) remains in foundations.
2026-11-16 /work — foundations task 10 (CI) merged as #82: eight checks on every PR, including the first real container build and a smoke test, a path-only gitleaks allowlist, and Dependabot over both Go modules, pip, docker and actions.

## Foundations complete — 2026-11-16

Part 1 of 6 of the sherwood rewrite is done: 11 tasks and one follow-up, merged as #64, #66, #67, #69, #71, #73, #74, #76, #77, #79, #81 and #82, with plan bookkeeping in #65, #68, #70, #72, #75, #78 and #84. The container builds and starts with example settings, refuses to start with the field named when a limit is missing, and runs an empty scheduler on the NYSE calendar. Money is exact decimals stored as text, no float can reach the money package, the wall clock is read only through the injected clock, secrets print as a mask, the logger writes only allowlisted fields, the broker helper answers only ping, and CI checks all of it. Open for later parts: interval jobs and the 02:00 backup need their own job kind; a broker helper error is only logged until the halt wiring lands; the rotating log file is still to do. Operator items: make the new CI checks required if wanted, check Dependabot's pip lock detection after its first run, and run the image on the NAS with real settings. The plan is archived to .harness/archive/PLAN.archive.20261116-foundations.md. Next: phone-app (now the active plan) and prices-and-rules run side by side.
2026-11-16 /work — phone-app task 1 (web server and identity) merged as #88; prices-and-rules task 1 (price sources, migration 0002) merged as #89 and task 2 (rule library) as #90. Design amended: approval devices are named by tailnet address. Next: phone-app 2 and 3 (migration 0003) and prices 5; then phone-app 6 and prices 3 (migration 0004).
2026-11-18 /work — phone-app task 3 (holdings and cash snapshots, migration 0003) merged as #92 and task 2 (installable app shell) as #93. Next: phone-app 4 (views) and 6 (helper login), prices 3 (runner and signals, migration 0004); prices 5 is in progress.
2026-11-18 /work — prices-and-rules task 5 (paper fill model and back-tester) merged as #95. It fixes the order in which a strategy's rules combine, which task 3's runner must follow. Next: prices 3 (runner and signals, migration 0004).
2026-11-18 /work — prices-and-rules task 3 (rule runner and signals, migration 0004) merged as #98; phone-app task 4 (Today and Portfolio views) as #99 and task 6 (broker helper login and read-only calls) as #100. The app layout redesign merged as #97 while the operator was still choosing a design; the choice stays open. Next: phone-app 5 (web push, migration 0005) and 7 (holdings import), prices 4 (16:30 job) and 6 (setup skill).
2026-11-18 /work — phone-app task 7 (read-only holdings import) merged as #102 and prices-and-rules task 4 (the after-close job with retries at 18:00 and 21:00) as #103. The operator kept design B from #97. Next: phone-app 5 (web push, migration 0005, in progress) then 8; prices 6 (setup skill) then 7.
2026-11-18 /work — phone-app task 5 (web push, migration 0005) merged as #105. Next: phone-app 8 (install and broker-login how-tos), then close out phone-app; prices 6 (setup skill) in progress, then prices 7.
2026-11-18 /work — prices-and-rules task 6 (strategy setup skill) merged as #107 and phone-app task 8 (install and broker-login how-tos) as #108.

## Phone-app complete — 2026-11-18

Part 2 of 6 of the sherwood rewrite is done: eight tasks merged as #88, #93, #92, #99, #105, #100, #102 and #108, plus the layout redesign #97 (design B, kept by the operator), with plan bookkeeping in #91, #94, #101, #104 and #106. Sherwood now serves an installable phone app over Tailscale Serve behind a login, anti-forgery and approval-device guard; its service worker caches only the shell. Today and Portfolio render from stored data in exact money types, holdings and cash are add-only snapshots (migration 0003), web push sends only fixed short alerts (migration 0005), and the broker helper has a terminal login and read-only holdings and cash calls that `sherwood import-holdings` uses once, with no order path and no retry. The how-tos cover installing on the NAS and the first broker login and import. Operator checks still open: Serve and the phone install, VAPID keys and a test push, the first broker login (note how long the session lasts), and the first real import compared with the broker's app, including whether `Cash:` is the right figure. The plan is archived to .harness/archive/PLAN.archive.20261118-phone-app.md, and prices-and-rules (one task left) is now the active plan.
2026-11-18 /work — prices-and-rules task 7 (rule library reference and setup how-to) merged as #110. The paper-trading plan was refined against the merged code in #111.

## Prices-and-rules complete — 2026-11-18

Part 3 of 6 of the sherwood rewrite is done: seven tasks merged as #89, #90, #98, #103, #95, #107 and #110, with plan bookkeeping alongside phone-app's. Sherwood fetches end-of-day prices from Tiingo with a Stooq cross-check and fails closed on a gap or a disagreement (migration 0002); the rule library holds eight pure rule types that signal on the day a condition starts; the rule runner records signals and per-holding suggestions under idempotency keys (migration 0004) and start-up refuses a strategy with bad rule settings; the after-close job runs at 16:30 with retries at 18:00 and 21:00 ET; the paper fill model and `sherwood backtest` replay history with no look-ahead; and the `strategy-setup` skill writes, checks and back-tests a strategy on the Mac. Operator checks still open: put both price keys on the NAS and watch the first real fetch, note which after-close attempt usually gets the day's bars, and run `/strategy-setup` once for real and copy the strategy to the NAS. The plan is archived to .harness/archive/PLAN.archive.20261118-prices-and-rules.md, and paper-trading is now the active plan.
2026-11-18 /work — paper-trading task 1 (orders, history and fills, migration 0006) merged as #113 and task 2 (risk check and the sectors map) as #114. Open for the operator: should protective sells skip the max-order-value check? Next: task 3 (halts and the stop switch, migration 0007).
2026-11-18 — the operator decided protective sells skip the max-order-value check; the risk check, the design (with a Document History row) and the settings reference were changed to match.
2026-11-18 /work — paper-trading task 3 (halts, the stop switch and reset, migration 0007) merged as #117. Next: tasks 4 (proposing orders from signals) and 5 (paper broker and execution) side by side.
2026-11-19 /work — paper-trading task 4 (proposing orders from signals, expiry) merged as #119 and task 5 (broker interface, paper broker, execution layer and the 09:35 send) as #120. Neither added a migration. Next: task 6 (approvals and orders views) and task 8 (backup, job alerts, runbook) side by side; task 7 after 6.
2026-11-19 /work — paper-trading task 6 (approvals and orders views) merged as #122 and task 8 (nightly backup, job alerts, runbook start) as #123. Neither added a migration. Next: task 7 (stop switch actions, limits from the app, reconciliation), the last task in paper-trading.
2026-11-19 /work — paper-trading task 7 (stop switch actions, limits from the app and reconciliation) merged as #125, with no migration. That was the last paper-trading task.

## Paper-trading complete — 2026-11-19

Part 4 of 6 of the sherwood rewrite is done: eight tasks merged as #113, #114, #117, #119, #120, #122, #125 and #123, with the protective-sell decision in #116 and plan bookkeeping in #115, #118, #121 and #124. Orders are tracked through their states with an append-only history and fills (migration 0006); every order passes the pure risk check, protective sells on a shorter list; halts, the stop switch and its reset are recorded (migration 0007) and thrown on broker errors, price disagreements, illegal transitions, unknown orders and reconciliation differences. After each evening's price run the day's signals become orders for the next session; buys and ordinary sells wait for approval on the Approvals view until 09:35 ET, protective stops are approved at once, and unapproved orders expire. At 09:35 the execution layer re-checks and sends each approved order exactly once, keeps one never-lowered resting stop per holding and resizes it before a trim, and never retries; the paper broker settles fills against the day's bars before the rules run. Throwing the switch declines and cancels buys, with stops cancelled only on a second confirmation; limits can be tightened from the app and never loosened; reconciliation runs at 09:00 and after the close; a checked backup runs at 02:00 every day; failed and missed jobs alert once; the runbook is started. Operator checks still open: set the backup folder and watch the first backup, check that Settings shows the file's limits after the first start, try a tightening and the stop switch from the phone in paper mode, and watch the first 09:35 send and 09:00 reconciliation. The plan is archived to .harness/archive/PLAN.archive.20261119-paper-trading.md, and research-feed, refined against the merged code, is now the active plan.
2026-11-20 — the operator decided a stock added to the watchlist from the feed is run through the rules of each strategy that opts in to the watchlist; research-feed task 5 and the plan's locked calls were updated to match.
2026-11-21 /work — research-feed task 1 (feed package, schema and storage, migration 0008) merged as #129. Next: tasks 2 (export and upload endpoints) and 3 (research skill, Mac script, launchd job) side by side.
2026-11-21 /work — research-feed task 2 (export and upload endpoints behind the feed token) merged as #131 and task 3 (research skill, Mac script and launchd job) as #132. Neither added a migration. Next: task 4 (Feed view, notes, explanations, stale note) and task 6 (research job how-to) side by side; then task 5 (the watchlist tap).
2026-11-21 — the queued live-trading plan was refined against the merged paper-trading and research-feed code: five tasks (helper order and account calls; the Go Robinhood adapter with a conformance suite; interval jobs with the 15-minute open-order and intraday loss checks; live wiring behind the setting, an in-app confirmation and the minimum paper period; the runbook and a first-live-session how-to). It stays queued until research-feed closes.
2026-11-21 /work — research-feed task 4 (Feed view, holding notes, signal explanations, 36-hour stale note) merged as #136 and task 6 (research job how-to) as #134. Neither added a migration. Next: task 5 (the watchlist tap with the per-strategy opt-in), the last research-feed task.
2026-11-21 /work — research-feed task 5 (the watchlist tap with the per-strategy `include_watchlist` opt-in) merged as #138, with no migration. That was the last research-feed task.

## Research-feed complete — 2026-11-21

Part 5 of 6 of the sherwood rewrite is done: six tasks merged as #129, #131, #132, #136, #138 and #134, with the operator's watchlist decision recorded in #127 and plan bookkeeping in #130, #133 and #137. `internal/feed` holds the export and feed schema with one shared check, append-only storage (migration 0008) and two boundary tests: the feed code cannot reach the trading path, and the trading path never reads the feed. The NAS serves the research export and takes feed uploads on arrival, both behind the Serve login plus the feed token and refusing browsers. On the Mac, `sherwood research-export` and `research-upload`, the research skill and a launchd wrapper run Claude headless with only read, own-folder write, web fetch and web search, never the repo or the token. The Feed view shows sourced candidate cases with their domains, Portfolio shows notes and the rules' suggestions, approval cards show the signal's explanation, and after 36 hours without a feed the notes hide and a quiet note shows, with trading unaffected. Adding a candidate to the watchlist from the app is recorded like a tightening, resets when the strategy file changes, and is run through the rules of every strategy that opts in; any buy still waits for approval. Operator checks still open: build the helper on the Mac and write `research.yaml`, do a check-only run and a first run by hand, install the launchd job and watch the first nightly feed arrive, and try the watchlist tap from the phone. The plan is archived to .harness/archive/PLAN.archive.20261121-research-feed.md, and live-trading, refined in #135, is now the active plan.
2026-11-21 /bugfix — Dependabot's auto-merge now waits on all eight CI jobs on the pull request's exact head commit (not only `Build (v1)`), refuses if any is missing, skipped, cancelled, failed or still running at 50 minutes, disarms an earlier arming on every push to a Dependabot branch, and arms only for that commit and only for patch and minor bumps. Found by the 2026-11-20 memory-quality sweep (AgentM task 206). Both repository rulesets still require only `Build (v1)`; widening them is the operator's call, proposed in the PR.

2026-11-21 /work — live-trading task 1 (the helper's order and account calls: place, cancel, lookup, open_orders, account; the safety test rewritten to pin the eight ops, the library methods and the two POST routes) merged as #141, with no migration. Tasks 2 and 3 can now run side by side.
2026-11-21 /bugfix — after an adversarial review of #140, the operator approved requiring seven of ci.yml's eight jobs in the "Branch Rules" ruleset (all but Go vulnerability check, which reads the live advisory database and has no bypass); done by API, strict mode unchanged. The Dependabot auto-merge now leaves those seven to GitHub and holds only the vulnerability check itself, re-arms on any push to a Dependabot pull request (so a branch update or lock.sh fix no longer strands it), counts a job's newest run, and never arms docker bumps. The duplicate "Require Checks before passing" ruleset and the up-to-date rule that leaves batched Dependabot PRs behind main are still the operator's call.
2026-11-21 — the operator turned off the "Branch Rules" ruleset's up-to-date rule (strict mode), so batched Dependabot pull requests no longer sit behind main after the first one merges; the seven required checks still have to pass on each head. The duplicate "Require Checks before passing" ruleset remains, with only `Build (v1)` and strict off.

2026-11-21 /work — live-trading task 3 (interval jobs, ThrowOnce, the open-order and daily-loss checks, one halt for a restarting helper) merged as #145, and task 2 (the Robinhood adapter, the brokertest conformance suite on fake, paper and robinhood, the eight-op contract test, supervisor health) merged as #146. Neither used a migration; 0009 is still free. Task 4 (live wiring and the gate) is next.

2026-11-21 /work — live-trading task 4 (the live-mode gate and wiring, #148; live fills, gone orders, fills at place time and lost stops, #149) merged, with no migration. Task 5 (the runbook and the first live session) is the last task.

2026-11-22 /work — live-trading task 5 (the live runbook and the first-live-session how-to) merged as #151, documentation only. That was the last live-trading task.

## Live-trading complete — 2026-11-22

Part 6 of 6 of the sherwood rewrite is done. Five tasks merged in six PRs, #141, #146, #145, #148, #149 and #151, with plan bookkeeping in #142, #147 and #150. No migration was used, so `0009` is still free.

What shipped:
- The broker helper offers exactly eight ops: place, cancel, lookup, open_orders and account, alongside the earlier ping, holdings and cash. Its safety test pins every op, library method and POST route. The client reference is a UUIDv5 of the idempotency key.
- The Go Robinhood adapter maps open orders back to sherwood's keys and flags foreign orders. Its health comes from the supervisor and the login state, and every outcome passes through one shared login alert.
- One conformance suite runs on the fake, the paper broker and the adapter, and the contract test runs all eight ops against the real helper with its library faked.
- The scheduler gained interval jobs. In live mode, every 15 minutes, sherwood checks open orders against the broker and checks the day's loss from the broker's account value, halting on `daily_loss`. An expired session or a crashing helper halts once.
- Live mode is built only when all three conditions hold: `mode: live`, the in-app confirmation (approval devices only), and the minimum paper period. The gate is read at start-up. The confirmation lapses on a new strategy file or a change of mode, and Settings and Today say why live trading is off.
- Live fills update the holdings and cash through a `fills` snapshot. The full reconciliation settles orders that have left the broker's book. A fill at place time is recorded. A lost resting stop halts trading and is re-placed at the next 09:35 at no lower a price.
- The runbook covers every halt cause in live mode, and a new how-to walks through the first live session.

Operator checks still open: the first live session, run by the operator only. The checklist in section 7 of the how-to gathers the checks from tasks 1 to 4:
- reply shapes and `ref_id` on each order type;
- stop size and fractional limits;
- whether `equity` is the right account value;
- which cash field to use, and the tolerance for fees and dividends;
- gtc stop expiry;
- foreign-order detection;
- session-expiry pushes.

Known gap: a partial fill that grows cannot be cleared by a reset, because no command settles an order by hand. A hand-settle command is a follow-up.

The plan is archived to .harness/archive/PLAN.archive.20261122-live-trading.md. All six parts of the rewrite are complete, and no plan is active.

## 2026-12-20 — Plan done: dividends paid into the books
v2.9.0 (PR #191, f8e90ab). Migration 0018; internal/dividends.Record; reconciliation records paid dividends before comparing cash (live: helper op `dividends`; paper: stored records on the ex-date); paper_only dividends left out of live cash comparison; reinvested halts. Deployed to the NAS 2026-12-20 01:40 ET.

## 2026-12-20 — hand orders and Propose now (v2.10.0)

- Operator asked to direct strategies with one-time actions. Chose: buy by hand, sell by hand, Propose now; every risk check including the daily cap; placing approves; paper and live.
- Built Propose now first (`internal/web/proposenow.go`), then hand orders (`internal/web/handorders.go`, `orders.New.Hand`/`HandKey`), strategy-page card, docs.
- The adversarial review caught sells adding up past the book and a shared notice; both fixed with tests (`sellsUnder`/`oversold`, id-keyed notices).
- PR #192 → 872de90, v2.10.0 released, deployed 21:24 ET. Mistake: a chained command tagged v2.10.0 on the old commit after the merge failed; the tag and release were deleted and redone. Lesson: never chain tag/release after a merge with `| tail` hiding its exit status.

## 2026-12-21 — Home opens on your money (branch home-redesign)

Design from agy (Gemini) on the operator's brief; operator ruled: Home as agy proposed, % chart, all four extras. Built in commits 508c2ba (Home, Holdings rename, Strategies folded into Home, order shortcuts, strategy settings on its page), 1cde993 (design amendment 2026-12-21, views table, how-tos), and the review-fix commit (escaped strategy links; same-date skip hides the total). go test ./..., golangci-lint v2.15.0 clean; check-wiki unchanged from main (14 structural, 3 soft, all pre-existing). Plan archived to PLAN.archive.20261221-home-redesign.md. PR #193 → 8d26d3c, v2.11.0 released, deployed 2026-12-22 01:28 ET.

## 2026-12-22 — a strategy may buy its own list (branch strategy-own-stocks)

Checking v2.11.0 on the NAS showed every buy proposed so far blocked by "On the watchlist or held": coins cannot be on the watchlist, so no coin buy could pass, and two strategies' stocks were not listed there. Operator approved the fix. `risk.Book.Stocks` (filled by `risk.NewBooks` from the strategy file) now passes the check. The crypto tests had covered sells only; `TestACoinIsBoughtSoldAndBoughtAgainOvernight` runs a coin through buy, sell and buy again.

The review also found the same-day rule blocked every second night's coin buy (09:25 sell, 15:50 buy). Operator approved exempting coins (`checker.sameDay`); stocks keep it, and a coin sold by its stop is still not bought back that day. Known, not fixed: proposal and the approval card measure a coin's daily loss from the previous stock trading day, not the previous calendar day as the send does. Also known, both for a coin strategy with a stop or daytime holds (older than this branch): at one run an approved sell and the stop's sell of the same coins can both go out, which halts on reconciliation (`execution.go` SendRun); and the daily loss of a coin bought today counts a fall from before it was bought.

PR #194 → 1aebe4e, v2.11.1 released, deployed to the NAS 2026-12-22 11:55 ET. The coin faults listed above are fixed on the next branch.

## 2026-12-22 — four coin faults (branch coin-stop-and-daily-loss)

Operator approved fixing the three known coin faults; the end-to-end test for the first found a fourth (a stop firing at the day's last run was dated for the next day and never sent). Fixes: `callOffStoppedSells` + `execution.CallOffSells`, `run.lessCoinSells` as the backstop, the run's own date in `coinProtect`, `Calendar.DayBefore` shared by proposal, card and send, and `orders.CoinsBought` → `risk.Book.Bought` for the daily loss. The card also now counts a coin's filled stop sell as protective. The review of the first version found four faults, all fixed with tests: a sell left `submitted` by a crash held back every later stop (the paper broker's `SettleRun` now settles a coin's unanswered orders at the strategy's next run, paper and live mode, so they neither block the stop nor sell twice); averaging today's buys could hide a loss on the coins kept (now lots, oldest sold first); an overnight stop's fill was missed by the same-day rule (`orders.CoinsStoppedOn`); and the card dated a late run by when it ran (`prices.LatestRunDate`). Each fix was undone in turn and a test failed each time. Not changed: a stock strategy with its own `runs:` still counts a stock bought today from the previous close; an approved buy of a coin still goes out at a run where its stop fires.

PR #196 → 16b4973, v2.11.2 released, deployed to the NAS 2026-12-22 17:12 ET. The 18:00 after-close retry then proposed the first stock buys to pass the risk check.

## 2026-12-22 — a tapped notification opens its page (branch notification-opens-its-page)

Operator tapped "buys waiting" and saw Holdings, not Approve. The alert's path was right; the request log could not tell a failed `navigate()` from a slow one (the phone is on FCM, so not the known iPhone bug), so the fix covers both: `sw.js` asks the open page to go (`askToOpen`, one second for an answer, then `navigate()`, then `openWindow()`), and `app.js` shows "Opening…" and goes. `testdata/notification.js` runs both scripts under Node from `TestTappingANotificationOpensItsView`; the page handshake was also run in headless Chromium. Not tested on a phone.

## 2026-12-22 — Approve shows short cards (same branch)

Operator found Approve convoluted: details hidden until expanded, one short sentence on expanding, the rest behind Learn more. Cards now follow that; `plainwhy.go` words each rule's order and tidies the stored reason's figures. The proposal-time verdict moved off the card (Activity still shows it). Looked at in headless Chromium at 375 and 320 px, light and dark, with made-up orders; not on a phone.

PR #198 → 9fb8631, v2.11.3 released, deployed to the NAS 2026-12-22 21:33 ET.

## 2026-12-22 — orders go out unless declined; lighter, wider pages (branch automatic-orders)

Operator asked for buys without a yes, bulk approval with single declines, and a lighter app that expands on a computer, designed with sub-agents, agy and Nano Banana. `limits.Automatic` (paper on, live off and lapsing with the mode) is read by `execution.claim`, which approves each waiting order just before its own send; `ExpireRun` now follows the send. `orders.Restore` takes back an operator's own decline. The web side plans the send in `orderplan.go`, so a row says when an order would not go and when declining one makes room for another. Approve became Orders; every template was rewritten, with a sidebar and two columns from 64rem. Ordinary sells are included (agent's call, in the amendment). Looked at in headless Chromium at 320, 390, 768, 1024 and 1440 px, light and dark, paper, live and halted, with made-up data; not on a phone.

Reviewed four times by the adversarial sub-agent and once by agy. The reviews found that an automatic sell could take an approved buy's place in the limits; the page now plans exactly as the send does (`planOrders`, `ahead`), send by send. The last pass: 5,400 random mixes with the real `risk.Standard`, no mismatch, nothing declined sent. Known limit: an order approved automatically and then lost to a crash can't be declined, and a restart within 15 minutes sends it. PR #199.

PR #199 → d4e1212, v2.12.0 released, deployed to the NAS 2026-12-22 23:07 ET. The live pages then took about 1.5 s longer each: the Orders tab's count ran every order's risk check on every page, and each check read the same prices again. Fixed on branch faster-orders-plan (`standing`, read once per day of orders; Home and Orders reuse their own plan for the count).

PR #200 → d848591, v2.12.1 released, deployed to the NAS 2026-12-22 23:37 ET. Every page now answers in about 0.2 s.

## 2026-12-22 — send an order anyway (branch override-a-limit)

Operator approved the day's orders, then found that an order the risk check holds back could not be sent at all, and asked to be able to override it. Send anyway on Orders approves one order over the limits of the operator's that refuse it (`risk.Result.Limit`), named on the page and stored with the approval (`orders.overrides`, migration 0019). It goes on top of those limits (`DayOrder.Override`), so it displaces nothing. Agent's calls, in the amendment: cash, shares held, market hours, the stop switch and the same-day rule can't be overridden, and orders refused as they were proposed now show on Orders too (`orders.Reopen`). Looked at on a 375 px screen in the built-in browser with made-up data; not on a phone.

Reviewed twice by the adversarial sub-agent. Fixed: overridden buys could pass the 50-holding ceiling; Send anyway could be offered and then refused because of approved orders the page had not counted (`orderCard.uncounted`); an order refused during a halt counted as on hold; a decline did not name an order it pushed out. Last comparison: 3,000 random mixes with the real check, handlers, `Send` and `SendRun`: no mismatch, no oversell, and none of 7,332 offers refused. Known, older than this: plain Approve can refuse an order the page shows as going when a limit was tightened after other approvals.

## 2026-12-25: stocks settle after an early close (branch settle-after-early-close)

First half day with a coin strategy running: the Dec 24 settlement stamped stock fills 13:00, after the coin's 16:00 record, and was refused (`holdings.ErrOutOfOrder`), which halted trading. `Book.NotBeforeRead` gives the settlement the newest record's time when it is sherwood's own; figures read from the broker after the close still refuse it. Covers `SettleRun` after downtime too.

PR #214 → 007c48d, v2.16.1 released and deployed to the NAS 2026-12-25. Missing above: PR #201 → b90b0b4, v2.13.0 released 2026-12-23.

## 2026-12-25: each order shows its case (branch order-fundamentals)

Operator asked for the reason a stock is recommended, with its fundamentals first and what makes it attractive or not. `stockcase.go` runs the strategy's filter rules again on the stored figures and sorts the rest against fixed yardsticks into "in its favor" and "worth weighing". Orders shows three figures and a tally on each row, and the case first once opened; Stock Detail leads with a Fundamentals card (the old one is now Results). No AI, and no order depends on it. Tried on the real prices and filings of every listed stock, which showed a one-off dividend read as a 3.4% yield: the pages now use `rules.RegularDividend`. The yield and payout rules still count one-offs, which is the operator's call to change. Looked at in headless Chromium at 320, 390 and 1280 px, light and dark, with made-up orders; not on a phone.

Reviewed once by the adversarial sub-agent: 11 defects, all fixed on the pages (missing data shown as a failed test and the reverse, figures rounded onto a limit, uneven dividends read as a yield, hand orders credited to a strategy). Twelve planted faults are now all caught. Left alone in the rules, since changing them changes what is bought: `min_dividend_yield` and `max_payout_ratio` count one-off dividends, `dividend_no_cut` takes a split's rounding for a cut, `positive_free_cash_flow` counts overlapping twelve-month periods as years, and a payer of under a year reads as paying nothing.

PR #216 → 1173d76, v2.17.0 released and deployed to the NAS 2026-12-26. Missing above: PR #215 → cd33226, v2.16.2 released and deployed 2026-12-26.

## 2026-12-27: a strategy holding a coin shows its value (branch coin-strategy-value)

Operator saw btc-overnight as "Not valued ... no checked close for CRYPTO:BTC" while the app had a price. `revalue` left out any strategy whose newest `book_values` row was skipped, which the after-close run writes every trading evening for a book holding a coin. It now values such a row from its cash and the newest prices, provided each is from the skipped date or later, and drops that date's skip so the account's line reaches today. Display only: nothing is recorded, and the pause and paper record are unchanged. Checked against a copy of the NAS data, before and after, including a made-up Monday evening. Five planted faults all caught.

PR #217 → 0cb2d99, v2.17.1 released and deployed to the NAS 2026-12-27. PR #219 → 38f69e9.

## 2026-12-27: a strategy that holds a changing share of one fund (branch trend-blend)

Operator asked for a rule that gives many trend rules an equal say and holds less when the price swings widely. New rule type `trend_blend` (24 checks on daily closes), alone in its strategy over one fund. `signals` now passes each book's value to the rules (`rules.Input.Capital`); the proposer works the target out again and trades only the gap, and makes no order if it no longer matches the signal. The back-test sizes it from the day's value. No strategy file is in the repo or changed on the NAS. Every order of three back-tests (639) matched a separate Python version but one, an exact tie that Python's floats got wrong. No linter on this Mac; CI runs it.

Reviewed once by the adversarial sub-agent: seven defects, all fixed. The worst: in live mode a buy that filled after the last fifteen-minute check was not in the book when the rules ran, so the rule bought the same gap again. The proposer now waits while an earlier order for the stock has no final result. Known limit: in live mode a buy that missed can therefore be tried again a day later than on paper.

PR #220 → 118c7ab. v2.17.2 (PRs #218, #219) released and deployed to the NAS 2026-12-27.

## 2026-12-28: a strategy whose record was handed on leaves the lists (branch replace-strategy)

Operator asked to replace one paper strategy with another, with the new one's back-test standing in for the days the old one ran. `book_values` is append-only, so the old one's days are set to nothing by newer rows and the originals stay. A strategy out of the file with nothing in its book and no recorded worth is now left out of Home and Strategies. One still worth something on any day stays listed. Display only.

## 2026-12-28: a capital change is not a return (branch capital-in-return)

Operator took up the follow-up to PR #217. The pages measured a return as the last value against the first, so money moved into or out of a strategy read as a gain or a loss, in the return, the worst drop and the chart. `books.Chain` measures the values one after another and moves the base with the capital; `books.ReadCapitalMoves` reads the moves from the settings history, each with the cash reading whose books it rewrote, because a late crypto-close run and the short ranges read the books as they stood at an earlier time. Home, Strategies, a strategy's page and the unassigned money all use it. Display only: nothing is recorded, and the pause keeps its own peak. Settings shows the whole account, which a move between books does not change.

Reviewed once by the adversarial sub-agent: two wrong numbers, both fixed. A move between a date's two runs was measured from the day before, and Home's account line dipped while only one side of a move had been valued (older than this change). Ten planted faults are caught.

PR #221 → 2205dd9.

v2.18.0 (PRs #220, #221) released and deployed to the NAS 2026-12-28.

PR #222 → 436c982. v2.18.1 released and deployed to the NAS 2026-12-28. That day's after-close run was the first with a `trend_blend` strategy in the file: skipped at 16:30 ET because one price source had no bars for the day yet, then succeeded at the 18:00 retry, with the fund priced and the strategy valued. It made no signal.
