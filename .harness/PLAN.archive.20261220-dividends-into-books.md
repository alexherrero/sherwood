# Plan: dividends paid into the books

Status: done (2026-12-20) — v2.9.0, PR #191 (f8e90ab), deployed to the NAS

**Goal.** A dividend paid into the account is recorded as cash in the book that owned the shares, in paper and live mode, so reconciliation no longer halts on it and each strategy's record includes its dividends.

**Why now.** Reconciliation halts on any cash difference. Today a dividend in live mode halts trading until the operator re-imports, and the re-import puts the cash in the unassigned book. The operator's earliest live date is about 2027-01-11, and two strategies hold dividend payers.

## Tasks

### Task 1 — record a dividend in the books (migration 0018)
Status: [x] — f72a914. Migration 0018 rebuilds holding_snapshots/cash_snapshots (0014's pattern; 0016 left the triggers and views as 0014 made them) with source `dividend`, and adds append-only `dividend_payments` (broker_id unique, cash_id unique) and `dividend_shares`. `holdings.SourceDividend`, `(*Book).Credit`, the Portfolio label "raised by a dividend paid in cash". `internal/dividends.Record` splits by shares as the record date began (Eastern midnight), using AsOf + BooksOf; floor to the cent, then leftover cents to the largest holders; mismatch or nothing recorded → all to unassigned with the reason. Tests: split/rounding, repeat skip, mismatch, early record date, unheld symbol, books read as of the record date, bad payments, out-of-order refusal; migration test keeps every row. main_test's migration count went to 18.
- Migration 0018: rebuild `holding_snapshots` and `cash_snapshots` (as 0014 did) to allow source `dividend`; add `dividend_payments` (one row per broker payment: broker id unique, symbol, amount, shares, record date, paid at, the cash snapshot it made) and `dividend_shares` (each book's part).
- `holdings.SourceDividend`, `(*Book).Credit`, and the Portfolio label.
- `internal/dividends`: `Record(ctx, tx, payment, at)` attributes a payment to the books by the shares each held as the record date began (the snapshot as of then). Shares that add up to the broker's position: split by shares, cents to the largest part first. Otherwise: all to unassigned, with the reason kept. Writes one snapshot with source `dividend`. A payment already recorded is skipped.
- Verify: unit tests for split, rounding, mismatch to unassigned, repeat skip, out-of-order refusal.

### Task 2 — paper and live recording in reconciliation
Status: [x] — c1f50b0. `broker.Dividend`, `DividendState` (paid/pending/reinvested/voided), optional `DividendLister`; the fake lists `Divs`. `dividends.Payment.Among` limits the books a payment is split between (live adapter: not paper_only; paper broker in live mode: paper_only). Paper broker `Dividends` pays stored records (raw per-share amount × shares held then — not split-adjusted, since held shares are actual shares at the ex-date) with `DividendSource` set from `primaryName` in main.go (registerTrading gained a divSource argument). Reconcile step `recordDividends` runs after settleListed and before compare: live since = newest import/reconcile cash reading, paper since = first holdings snapshot; reinvested and unrecordable payments are differences; listing failure is a broker-error halt. `paperDrift` adds paper dividends since the last broker reading. Executor got a `live` flag. Tests: live paid/before/pending/repeat, reinvested halts, failed listing halts, paper dividend in live mode left out of the cash compared, paper-mode end to end with the real paper broker.
- `broker.Dividend` and the optional `broker.DividendLister` (`Dividends(ctx, since)`); fake and conformance.
- Paper adapter: pays each stored dividend (research data, split-adjusted) on its ex-date, on the shares held as the ex-date began, per book. Id `paper:<symbol>:<ex-date>`.
- Reconcile: before `compare`, in its own transaction, record each paid dividend not yet recorded, paid after the latest import. A reinvested dividend halts with a reason naming dividend reinvestment; a pending one waits.
- Verify: paper end-to-end test (a holding through an ex-date gets the cash in its book, reconcile stays clean); live-shaped test with the fake (paid, pending, reinvested, before the import).

### Task 3 — the broker helper's `dividends` op
Status: [x] — 7cea8a9. Read robin-stocks 3.4.0's public source: `dividends_url()` is `https://api.robinhood.com/dividends/`, get_dividends pages with no query; fields id, account, instrument, amount, position, withholding, nra_withholding, record_date, paid_at, state, drip_enabled; states include paid and reinvested. Helper op `dividends` (no args): other accounts left out, amount less withholding, states mapped (reverted→voided, unknown → bad reply), instrument looked up once per stock. Safety pins (op, library method, `dividends/` route, BROKER_OP_ARGS), fakes, README. Go adapter `Dividends` with bad-reply cases, unit test, and the contract test against the real helper (needs Python ≥3.12 on PATH; the system python3 is 3.9 — a scratch 3.12 venv ran 700 helper tests and the contract test). `liveAdapter` now requires DividendLister.
- Read-only op `dividends`: GET the dividends list (paginated, API host only), symbols from instruments under the instruments route; returns id, symbol, amount, position, record date, paid at, state.
- Safety test pins (op, library method, route), fakes, README; Go adapter method, fake helper, contract test.
- Verify: Python and Go tests; no agent calls the broker.

### Task 4 — docs, release, deploy
Status: [x] — design amendment (2026-12-19 row; body: the 09:00 row and the reconciliation paragraph), runbook cash row plus reinvested and unrecordable rows, first-live checklist item for the first dividend, and the stale back-test how-to line fixed. PR #191 CI green on every check; merged as f8e90ab; released v2.9.0. NAS deploy 2026-12-20 01:40 ET: DB backup sherwood-2026-12-20-pre-v2.9.0.db, compose .bak-20261220-v2.9.0, log 2.9.0 / migrations 1 / hash 852a1ea1…9e6f / restarts 0. Nothing held yet, so the first paper reconciliation pays nothing.
- Design amendment, runbook cash row, first-live-session checklist (the dividends reply shape), settings/portfolio wording.
- Release, deploy to the NAS outside 16:15–21:30 ET.

## Locked design calls
- **The broker is the record of a live dividend.** Its paid date and amount are what reached the cash; computing them from Tiingo would credit on the ex-date, weeks before the cash arrives, and halt in between.
- **Paper mode pays from the stored dividend records on the ex-date.** The paper broker keeps no cash of its own, so nothing would ever pay it otherwise.
- **Attribution by shares held as the record date began.** A strategy gets the dividend on the shares its book owned; shares that do not add up go to unassigned, never to a strategy.
- **Reinvested dividends halt.** They change holdings; supporting them is out of scope, and the runbook says to turn reinvestment off.
- **Interest, fees and deposits still halt.** Out of scope.
