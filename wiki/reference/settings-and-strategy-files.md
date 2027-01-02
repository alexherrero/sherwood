# Settings and strategy file reference

Sherwood reads two YAML files when it starts. The **settings file**, `settings.yaml`, says who may use the app and holds the app's own keys. The **strategy file**, `strategy.yaml`, holds your strategies, the risk check's limits and the watchlist. This page lists every field in both files: its type, whether it is required, the values it accepts, what it means, and the error you see when it is wrong.

The repo ships `settings.example.yaml` and `strategy.example.yaml` at its root. Every value in them, and on this page, is a placeholder that shows the shape of the file. None of it is a recommendation or anyone's real portfolio.

## Where the files live

Both real files live only in sherwood's application-data folder on the NAS, the same folder that holds the database. They are never committed: their names are in `.gitignore`, so a copy left in a checkout by mistake is not picked up by git.

The Compose file mounts that folder into the container at `/data`, and sherwood looks for the files there by default. You can point it elsewhere with a flag or an environment variable:

| File | Default path in the container | Flag | Environment variable |
|---|---|---|---|
| `settings.yaml` | `/data/settings.yaml` | `--settings` | `SHERWOOD_SETTINGS` |
| `strategy.yaml` | `/data/strategy.yaml` | `--strategy` | `SHERWOOD_STRATEGY` |

| File | Written by | Who can read it |
|---|---|---|
| `settings.yaml` | You, by hand, starting from `settings.example.yaml` | Its owner only. It holds the feed token and the web push private key. |
| `strategy.yaml` | The setup skill on your Mac, which you then copy to the NAS yourself | It holds no secrets, but keep it where only you can change it. |

The broker login is in neither file. The broker helper keeps it in its own owner-only file, which you fill in by running the helper's login command on the NAS. The Go application never reads that file.

## How sherwood reads both files

Sherwood checks both files every time it starts, settings file first, and **refuses to start if either one fails**. It does not fall back to defaults or skip a bad field. The container log then shows one error that lists every problem it found in that file, so you can fix them all before the next try. The strategy file is checked once the settings file passes. When both pass, the log records the strategy file's hash and the mode.

```text
refusing to start: strategy file is invalid: limits.max_order_value is missing; strategy "example-trend": rules[0] has unknown rule type "moon_shot" (known types: [moving_average_cross breakout momentum_ranking pullback fixed_stop trailing_stop size_fixed_amount size_by_risk overnight_hold buy_and_hold dividend_history dividend_no_cut min_dividend_yield max_payout_ratio max_pe min_return_on_equity max_debt_to_equity positive_free_cash_flow size_share_of_capital trend_blend])
```

Each problem names its field by its path in the file, such as `limits.max_order_value` or `notifications.web_push.contact`. A problem inside a strategy names the strategy, such as `strategy "example-trend": capital is missing; give the dollars the strategy starts with, such as capital: "1000.00"`, or its position, such as `strategies[1].name is missing`, when it has no name yet.

A few rules apply to the whole of both files:

- **Unknown fields are refused.** A misspelled field name is an error, not something quietly ignored: `yaml: unmarshal errors: line 70: field extra_field not found in type config.strategyFile`.
- **A field may appear only once.** Writing it twice is refused: `mapping key "version" already defined at line 1`.
- **One document per file.** A second `---` document is refused: `the file holds more than one YAML document`. An empty file is refused: `the file is empty`.
- **Single values stay single.** A list or a mapping where one value belongs is refused: `line 3: expected a single value, not a list or a mapping`. YAML aliases (`*name`) are refused in the same places.
- **Secrets never appear in an error.** When the YAML library would quote the value it could not read, sherwood replaces it with `(value hidden)`, so a token pasted into the wrong field is never repeated in the log. Errors keep their line numbers.
- **These shape errors stop the check early.** A YAML mistake like the ones above is reported on its own; fix it, and the next start lists the field-by-field problems.
- **A missing file is a different error.** If the file cannot be read at all, the log shows the reason, for example `refusing to start: reading settings file: open /data/settings.yaml: no such file or directory`.

## Settings file

Every field in the table below is required, and none has a default. The exceptions are the `backup` and `research` sections, which the file may leave out; their own sections, [backup](#backup) and [research](#research), explain what happens then.

```yaml
tailnet_login: you@example.com
approval_devices:
  - "100.64.0.10"
feed_token: "replace-me-with-a-long-random-feed-token"
notifications:
  web_push:
    vapid_public_key: "replace-me-with-the-vapid-public-key"
    vapid_private_key: "replace-me-with-the-vapid-private-key"
    contact: "mailto:you@example.com"
mode: paper
data_dir: /data
database_path: /data/sherwood.db
backup:
  dir: /backup
  keep: 14
research:
  sec_contact: "Your Name you@example.com"
```

| Field | Type | Required | Accepted values |
|---|---|---|---|
| `tailnet_login` | text | yes | A login with no spaces |
| `approval_devices` | list of tailnet addresses | yes | At least one; each an IPv4 address in `100.64.0.0/10` or an IPv6 address in `fd7a:115c:a1e0::/48`; no repeats |
| `feed_token` | secret text | yes | At least 32 characters |
| `notifications.web_push.vapid_public_key` | text | yes | Any non-empty value; notifications work only with a real key (see below) |
| `notifications.web_push.vapid_private_key` | secret text | yes | Any non-empty value; notifications work only with a real key (see below) |
| `notifications.web_push.contact` | text | yes | Starts with `mailto:` or `https://` |
| `mode` | `paper` or `live` | yes | Exactly `paper` or `live`, in lower case |
| `data_dir` | path | yes | An absolute path |
| `database_path` | path | yes | An absolute path |
| `backup.dir` | path | no, but every nightly backup fails without it | An absolute path to a folder that already exists |
| `backup.keep` | whole number | no; 7 when left out | 1 to 366 |
| `research.sec_contact` | text | no, but no SEC figures are fetched without it | At most 200 printable characters, holding an email address |

### `tailnet_login`

The one tailnet login sherwood accepts, written exactly as Tailscale Serve reports it. Tailscale Serve adds the caller's login to every request, and sherwood turns away any request from a different login, or with no login at all. The match is exact, letter case included.

- `tailnet_login is missing`
- `tailnet_login must not contain spaces`

### `approval_devices`

The devices that may approve or decline an order, turn automatic orders on or off, and reset the stop switch, listed by their tailnet addresses. List at least one, usually your phone. Tailscale Serve tells sherwood the address of the device that is calling but not its name, so sherwood identifies a device by its address.

Find each device's address in your tailnet's machine list, or by running `tailscale ip` on the device. Tailscale gives every device an IPv4 address between `100.64.0.0` and `100.127.255.255`, and an IPv6 address starting `fd7a:115c:a1e0:`; either one works. Put quotes around an IPv6 address. Write the address on its own, with no port, range or interface name. Two spellings of the same address count as a repeat.

Every other action, and every page, is open to any of your devices signed in with your tailnet login.

- `approval_devices is missing or empty; name at least one device, such as your phone`
- `approval_devices[0] must be a device's tailnet address, an IPv4 address in 100.64.0.0/10 or an IPv6 address in fd7a:115c:a1e0::/48`
- `approval_devices lists "100.64.0.10" more than once`

The message for a wrong entry does not repeat what you wrote, in case it was a secret pasted into the wrong field.

### `feed_token`

The token the research job presents to read the research export and upload a new feed. It can do nothing else. Use at least 32 random characters, and replace the example's placeholder: a token copied from the example would be public. Sherwood keeps it in a type that prints as a mask, so it never reaches a log.

- `feed_token is missing`
- `feed_token is too short; use at least 32 random characters`

#### What the token opens

The token opens two routes, and nothing else. Each one is reached the same way as the app, through Tailscale Serve, so the Mac must be signed in to the tailnet as your `tailnet_login`; a tagged device or another login is refused before the token is looked at. The script then sends `Authorization: Bearer <feed_token>`. These routes keep no session cookie and need no form token, and a request from a browser is refused.

| Route | What it does |
|---|---|
| `GET /research/export` | Answers with the research export as JSON, built at that moment: each stock you hold or watch, once, with whether it is held or watched and its last 30 checked closing prices, plus the signals of the latest rules run with their keys and the rules' own reasons. It never holds share counts, costs, cash, balances, orders or account details. |
| `POST /feed/upload` | Takes a feed file as `application/json`, up to 1 MiB. A file that does not match the feed schema is refused with `400` and nothing is stored. Otherwise each item that breaks a rule (no source, a link that is not http or https, a note on a stock you do not hold, a case with no weaknesses or with a figure that is not a plain number, and so on) is dropped, the rest are stored with the upload in one go, and the answer gives the upload's number, how many items were kept, and each dropped item with its reason. An upload only ever adds to the feed. |

A missing or wrong token gets `401`. The request log names the route, the status and a short reason, and never the token or the file's contents.

### `notifications.web_push`

The keys for web push notifications to the phone app.

- **`vapid_public_key`** is the public half of the VAPID key pair. The phone app uses it to subscribe to notifications.
- **`vapid_private_key`** is the private half. It signs each notification, is kept as a secret like the feed token, and never reaches a log.
- **`contact`** is the address push services may use to reach the sender: a `mailto:` address or an `https://` page.

Generate your own key pair; the example's values are not keys. Both halves are base64url text without padding, the form most web push tools print: the public key is 87 characters (a 65-byte P-256 point) and the private key 43 characters (a 32-byte P-256 key). On the NAS, `openssl` makes a pair without any other tool:

```sh
openssl ecparam -name prime256v1 -genkey -noout -out vapid.pem
openssl ec -in vapid.pem -outform DER | tail -c 65 | base64 | tr '/+' '_-' | tr -d '=\n'; echo   # vapid_public_key
openssl ec -in vapid.pem -outform DER | head -c 39 | tail -c 32 | base64 | tr '/+' '_-' | tr -d '=\n'; echo   # vapid_private_key
rm vapid.pem
```

`npx web-push generate-vapid-keys` prints a pair in the same form.

The checks below only make sure each field is present. Sherwood checks the keys themselves when it starts: if the private key cannot be read, or the public key is not its other half, sherwood still starts but logs `notifications are off` with a reason naming the field, and the Settings view says notifications are not set up. Changing the key pair later means every device has to turn notifications on again.

- `notifications.web_push.vapid_public_key is missing`
- `notifications.web_push.vapid_private_key is missing`
- `notifications.web_push.contact is missing`
- `notifications.web_push.contact must start with mailto: or https://`

### `mode`

Whether orders go to the paper ledger or to the broker. Sherwood starts in `paper`. There is no default, so you choose the mode on purpose.

`live` alone sends nothing. Orders go to the broker only when sherwood starts with all four of these: `mode: live`, live mode confirmed on Settings from an approval device, a paper record at least [`min_paper_weeks`](#limits) long, and no [paper deposit](#strategy-books) newer than the newest import from the broker. A new strategy file or a change of mode ends the confirmation. [Run the first live session](../how-to/run-the-first-live-session) walks through it, and the [runbook](../operational/runbook#going-back-to-paper-mode) covers going back to paper.

Starting in another mode than last time declines every buy and ordinary sell not yet sent, so none approved on paper goes out with real money. In live mode, changing a strategy's `paper_only` does the same for that strategy's orders. Protective stops are not declined: the next 09:35 send places one for each holding its stop rules give one to, so import your real holdings before you go live. A declined order is not made again that evening; approve new ones after the next evening run, or [place one by hand](../how-to/place-an-order-by-hand).

A strategy with [`paper_only: true`](#crypto-in-a-strategy) stays on paper in live mode: its orders go to the paper ledger beside the live strategies' real ones, and never reach the broker. A strategy holding crypto must set it before sherwood starts in live mode.

- `mode is missing; set it to "paper" or "live"`
- `mode is "Paper", but it must be "paper" or "live"`

### `data_dir` and `database_path`

`data_dir` is the application-data folder as the container sees it, and `database_path` is the SQLite database file. Both must be absolute paths inside the folder the Compose file mounts, which is `/data` in the example, so the database is kept on the NAS rather than inside the container.

- `data_dir is missing`
- `data_dir is "data", but it must be an absolute path`
- `database_path is missing`
- `database_path is "sherwood.db", but it must be an absolute path`

### `backup`

Every night at 02:00 US Eastern, on every day of the week including weekends and holidays, sherwood copies its database into the folder named by `backup.dir`. It makes the copy while it keeps running, then opens the copy and checks that every table holds the same number of rows as the live database did at the moment of the copy. Only a copy that passes is kept, under the name `sherwood-YYYY-MM-DD.db`, and only then is the oldest copy beyond `backup.keep` removed. A copy that fails is deleted, so the older good copies always stay.

`backup.dir` is the folder as the container sees it. Mount your NAS backup share into the container in the Compose file, ideally from a different disk or share than the data folder, and point `backup.dir` at the place you mounted it. For example, with this line under `volumes` in `compose.yaml`:

```yaml
      - /path/to/your/backup-share/sherwood:/backup
```

the settings file says `dir: /backup`. The container's user (10001, unless you set `user:` in the Compose file) must be able to write to that folder.

Sherwood never creates the backup folder. If the share is not mounted, the backup fails and tells you, rather than quietly writing copies onto the container's own disk.

If you leave `backup` out, or leave out `dir`, sherwood still starts. It logs a warning at start-up, and every nightly backup then fails, so Activity's Jobs list shows the backup job as failed and your phone gets "The nightly backup failed" once a night until you set the folder. `keep` defaults to 7 copies.

When a backup fails for any reason, your phone gets one "The nightly backup failed" notification for that night, however many times it is retried, and Activity's Jobs list shows what went wrong in the backup job's last run. To restore from a copy, follow the [runbook](../operational/runbook#restoring-a-backup).

- `backup.dir is "backup", but it must be an absolute path`
- `backup.keep is 400, but it must be from 1 to 366`

### `research`

Every trading day at 22:30 US Eastern, the research data job fetches what the filter rules and the stock pages need for every stock on the watchlist, in a strategy's `stocks` or held. It fetches each stock's dividend record back 25 years once, from Tiingo with the price token, at most 30 stocks a night to stay inside Tiingo's hourly limit, and its figures from the SEC's filings once a week. Run `sherwood fetch-research` in the container to fetch now instead of waiting.

The SEC asks every program that reads its data to say who runs it, so `research.sec_contact` holds your name and an email address, such as `Your Name you@example.com`. Sherwood sends it to the SEC only, as the request's User-Agent, and never logs it or shows it in an error. Left out, sherwood still starts and logs a warning; the stock pages then show no fundamentals, and the filter rules that read them hold back every buy.

A fetch that fails is logged and tried again at the next run, and the data stored before stays in use. A stock the SEC has no company for, such as an ETF or a fund, gets no figures, and its page says why.

- `research.sec_contact must hold a name and an email address, such as "Your Name you@example.com"`

## Strategy file

The strategy file has five top-level fields. `sectors` is needed only when a strategy has a sector limit, its own or the top level's:

```yaml
version: 1
limits:
  max_stock_share: 0.10
  max_order_value: "100.00"
  max_orders_per_day: 3
  max_loss_from_peak: 0.15
  daily_loss_limit: "50.00"
  max_sector_share: 0.30
  max_limit_distance: 0.05
  buy_limit_margin: 0.01
  fractional_shares: false
  price_cross_check_tolerance: 0.02
  min_paper_weeks: 4
watchlist:
  - AAPL
  - MSFT
  - KO
sectors:
  AAPL: technology
  MSFT: technology
  KO: consumer-staples
strategies:
  - name: example-trend
    capital: "1000.00"
    stocks: [AAPL, MSFT]
    limits:
      max_holdings: 10
    rules:
      - type: moving_average_cross
        settings:
          fast_days: 20
          slow_days: 50
```

### The file's hash is its version

When sherwood loads the strategy file it takes a SHA-256 hash of its exact bytes, and every signal records that hash. You can therefore always tell which version of your rules made which trade. Because the hash covers every byte, **any change to the file is a new version**: a new limit, a reordered list, an extra space or an edited comment all give a new hash.

### Numbers

The strategy file uses three kinds of number.

| Kind | Written as | Meaning | Errors |
|---|---|---|---|
| **Share** | A plain decimal such as `0.10` | A fraction of the whole, so `0.10` means 10% | `… must be greater than 0`, `… must be at most 1 (it is a share, so 0.10 means 10%)` |
| **Amount** | A plain decimal such as `"100.00"`, at most two decimal places | US dollars | `… must be greater than 0`, `… an amount has at most 2 decimal places` |
| **Whole number** | Digits only, such as `3` | A count | `line 6: expected a whole number such as 3` |

Shares and amounts are read from the exact text you wrote and never pass through a floating-point number, so `0.10` stays exactly `0.10`. Quoting is optional; the example quotes amounts to make them easy to tell apart from shares. Only plain decimals are accepted: `1e-1`, `.5`, `+0.5`, `NaN` and `.inf` are refused with `line 3: expected a plain decimal number such as 0.05 or 250`. A whole number refuses a fraction rather than rounding it, so `3.5` is an error and never quietly becomes `3`.

### `version`

| Type | Required | Accepted values |
|---|---|---|
| whole number | yes | `1` |

The format version of the file. This build of sherwood reads version 1 only.

- `version is missing`
- `version is 2, but this build reads version 1`

### `limits`

The risk check's limits. **The code holds no default for any limit.** Every limit except `max_sector_share` and `max_loss_from_peak` must be written in the file, and sherwood refuses to start while any one is missing, so no limit is ever set by accident. If the whole `limits` section is missing, the error says `limits is missing` and then names each required limit.

| Field | Kind | Required | Accepted values | Example |
|---|---|---|---|---|
| `max_stock_share` | share | yes | Above 0, at most 1 | `0.10` |
| `max_order_value` | amount | yes | Above 0, at most 2 decimal places | `"100.00"` |
| `max_orders_per_day` | whole number | yes | 1 or more | `3` |
| `max_loss_from_peak` | share | no, if every strategy sets its own | Above 0, below 1 | `0.15` |
| `daily_loss_limit` | amount | yes | Above 0, at most 2 decimal places | `"50.00"` |
| `max_sector_share` | share | no | Above 0, at most 1; leave it out for no sector limit | `0.30` |
| `max_limit_distance` | share | yes | Above 0, below 1 | `0.05` |
| `buy_limit_margin` | share | yes | 0 or above, below 1, and no larger than `max_limit_distance` | `0.01` |
| `fractional_shares` | `true` or `false` | yes | `true` or `false` | `false` |
| `price_cross_check_tolerance` | share | yes | Above 0, below 1 | `0.02` |
| `min_paper_weeks` | whole number | yes | 1 or more | `4` |

A missing limit gives `limits.<name> is missing`, for example `limits.max_order_value is missing`. A value out of range names the field, its value and the rule, for example `limits.max_stock_share is 10, but it must be at most 1 (it is a share, so 0.10 means 10%)`.

`max_stock_share`, `max_order_value`, `max_orders_per_day`, `max_loss_from_peak`, `daily_loss_limit` and `max_sector_share` are each strategy's defaults: a strategy that leaves one out of its own [`limits`](#a-strategys-own-limits) uses the value here. Every one of them is measured against that strategy's own book, so stocks and cash no strategy owns, such as stocks you manage by hand, never count toward a limit.

A single order can go over one of these limits, `max_limit_distance` or `max_holdings` with **Send anyway** on Orders. The limit stays as it is for every other order.

- **`max_stock_share`** is the largest share of a strategy's book one stock may hold after a buy fills: the book's cash plus its shares at their last closes. The risk check applies it to buys.
- **`max_order_value`** is the largest value of a single order, in dollars. It applies to buys and ordinary sells. Protective sells (stop-loss and trailing-stop sells) skip it, so a holding that has grown past it still keeps a stop for every share.
- **`max_orders_per_day`** is the most orders one strategy sends in one trading day; other strategies' orders do not count. Protective sells, which cut a loss, do not count against it and are never blocked by it. Error when below 1: `limits.max_orders_per_day is 0, but it must be at least 1`.
- **`max_loss_from_peak`** is how far a strategy's book may fall below its highest recorded value before the strategy pauses (see [A strategy's own limits](#a-strategys-own-limits)). It may be left out here only when every strategy sets its own: `strategy "example-trend": limits.max_loss_from_peak is missing; set it in the strategy's limits or in the file's top-level limits`.
- **`daily_loss_limit`** is how much one strategy may lose over one trading day, in dollars, before it stops trading for the next session. After each close the risk check measures the strategy's current shares at the latest closes against the closes of the trading day before. When the loss reaches the limit, that strategy's buys and ordinary sells are refused until a later close shows a smaller loss; its protective sells still go through, and other strategies trade on. A stock without both closes refuses the strategy's orders, because the loss cannot be measured.
- **`max_holdings`** is no longer a top-level limit: each strategy sets its own. A file that still has it here is refused with a message that names the value to move: `limits.max_holdings is no longer set for the whole portfolio: each strategy sets its own, from 1 to 50. Move it into each strategy as limits: max_holdings: 20, and delete it from the top-level limits`.
- **`max_sector_share`** is the largest share of a strategy's book in one sector, counting the strategy's shares, its buys not yet filled, and the buy being checked. It is optional; leave the line out to turn the sector check off for every strategy that does not set its own. When a strategy has one, the [`sectors`](#sectors) map must give each of its stocks a sector.
- **`max_limit_distance`** is how far a buy's limit price may sit from the last close, as a share of that close. A buy whose limit price is further away is refused.
- **`buy_limit_margin`** is how far above the previous close a buy's limit price is set, as a share of that close. It may be 0. It may not be larger than `max_limit_distance`, because then every buy would be refused: `limits.buy_limit_margin (0.06) is larger than limits.max_limit_distance (0.05), so every buy would be refused`.
- **`fractional_shares`** turns fractional share counts on. When it is `false`, share counts are rounded to whole shares.
- **`price_cross_check_tolerance`** is how far the two price sources may disagree on a stock, as a share of its price, before that stock gets no signals for the day.
- **`min_paper_weeks`** is the fewest weeks of paper trading before you can turn on live mode from the phone app.

### Changing a limit

Limits can move in only one direction from the phone, and that is on purpose.

- **Tightening from the phone.** The phone app's Settings screen shows each risk check limit with the strategy file's value and the value in force, and a form to tighten one: `max_stock_share`, `max_order_value`, `max_orders_per_day`, `daily_loss_limit`, `max_sector_share` (which may be set from the phone even when the file leaves it out) and `max_limit_distance` (never below `buy_limit_margin`). A tightened `max_stock_share`, `max_order_value`, `max_orders_per_day`, `daily_loss_limit` or `max_sector_share` caps every strategy above its new value, including one that sets its own. A strategy's own page tightens its limits alone, `daily_loss_limit` and `max_sector_share` included, recorded as `strategies.<name>.<limit>`. Only an approval device can tighten a limit. A tightened limit applies at once, to the proposal, the approval check and the 09:35 send alike, and is recorded in the database with its time, its old and new values, and the source `phone`. A value that is not tighter than the one in force is refused. The strategy file itself is not changed. `buy_limit_margin`, `fractional_shares`, `price_cross_check_tolerance` and `min_paper_weeks` are shown but change only in the file.
- **Loosening at the NAS.** To loosen a limit, edit the strategy file on the NAS and restart sherwood. A loosening is therefore always a deliberate act at the NAS, never a tap on the phone. The edit gives the file a new hash, so later signals show the new version. At start-up, sherwood records the new hash and every limit the edit changed, with the source `nas`, and the tightenings made from the phone under the earlier file stop applying: the limits in force are the new file's until you tighten one again.

### `watchlist`

| Type | Required | Accepted values |
|---|---|---|
| list of stock symbols | no | Well-formed symbols, no repeats; may be empty |

Stocks to follow and that any strategy may buy, besides its own `stocks`. The risk check refuses a buy of a stock that is not in the strategy's `stocks`, on the watchlist in force or already held. A strategy's own stocks do not need repeating here.

#### Adding a stock from AI Ideas

Holdings' AI Ideas segment has an **Add to watchlist** button on each candidate case. Only an approval device can use it. The tap adds the stock to the **watchlist in force**: the file's watchlist plus the stocks added from the app. It does not change the file. The addition is recorded in the database with its time and the source `phone`, and Settings lists it under recent changes.

- The tap itself makes no order and no signal. From the next evening's run, the stock's prices are fetched, the research export lists it as watched, and the risk check counts it as watched.
- Only a strategy that sets [`include_watchlist: true`](#strategies) runs its rules over it. Any buy those rules make is proposed, risk-checked and can be declined like any other. A strategy without `include_watchlist` never signals on it.
- Additions last until the strategy file changes, just as a limit's tightening does. When sherwood starts with a new file, the watchlist in force is that file's again. To keep a stock for good, write it into `watchlist` in the file.
- While a strategy that has `include_watchlist` has a sector limit in force (`max_sector_share`, from the file or tightened from the phone), a stock the file's `sectors` does not cover cannot be added from the app, because the risk check could not measure a buy of it. The Feed card says so instead of showing the button. To watch it, add it to `watchlist` and give it a line under [`sectors`](#sectors) in the file, then restart. You can also give a sector to a stock you might add later; `sectors` may list stocks that are on no list yet.

A stock symbol is written in capital letters and digits, starts with a letter, may have one `.` or `-` followed by a share-class suffix (as in `BRK.B`), and is at most 10 characters long.

- `watchlist[0] is "aapl", which is not a stock symbol (capital letters, digits, and one . or - for a share class)`
- `watchlist lists AAPL more than once`

### `sectors`

| Type | Required | Accepted values |
|---|---|---|
| mapping of stock symbol to sector name | only when `limits.max_sector_share` is set | Well-formed symbols; each sector a name of at most 40 characters on one line, with no space at either end |

Each stock's sector, for the sector limit. The risk check adds up what the buying strategy holds in the buy's sector and refuses the buy if the sector would then be more than its `max_sector_share` of the strategy's book. Sherwood has no sector feed, so you give the sectors here. Name them however you like, but spell each one the same way every time: `technology` and `Technology` are two different sectors.

When a strategy has a `max_sector_share`, its own or the top level's, every stock in its `stocks` needs a sector, and so does every stock on the watchlist when it has `include_watchlist`. Sherwood refuses to start until each has one. The risk check refuses that strategy's buy of any stock without one. A stock added from AI Ideas needs a sector here before it can be added while such a strategy has a sector limit in force. When no strategy has a sector limit, `sectors` may be left out; any entries you do write are still checked.

```yaml
sectors:
  AAPL: technology
  MSFT: technology
  KO: consumer-staples
```

- `sectors is missing, but max_sector_share is set for strategy "example-trend", so each of its stocks needs a sector`
- `sectors has no sector for KO, but max_sector_share is set for strategy "example-pullback"`
- `sectors.KO is empty; give the stock's sector, such as technology`
- `sectors.KO is " consumer-staples", which starts or ends with a space`
- `sectors.KO is not a sector name (at most 40 characters, on one line)`
- `sectors has "ko", which is not a stock symbol (capital letters, digits, and one . or - for a share class)`

### `asset_classes`

| Type | Required | Accepted values |
|---|---|---|
| mapping of symbol to class | no | Well-formed symbols; each class `stock`, `etf` or `bond_etf` |

What kind of security each symbol is. A symbol you leave out is a stock. Sherwood trades every class the same way: the same prices, sessions, orders, rules and risk check. The class shows as a tag in Holdings, Stock Detail and the strategy page, and as `class` in the research export. "Bonds" here means bond ETFs, which trade like stocks; individual bonds aren't supported.

An ETF or bond ETF with no entry under `sectors` counts under its class name (`etf` or `bond_etf`) for the sector limit, so you don't have to give a fund a sector. Give it one when you want it counted with a sector you already use.

```yaml
asset_classes:
  VTI: etf
  BND: bond_etf
```

- `asset_classes.BND is "bond"; give stock, etf or bond_etf`
- `asset_classes has "bnd", which is not a symbol (capital letters, digits, and one . or - for a share class)`

### `strategies`

| Type | Required | Accepted values |
|---|---|---|
| list of strategies | yes | 1 to 10 strategies |

Each strategy is a named set of rules, the stocks it may trade, and the dollars it starts with.

- `strategies is missing or empty`
- `strategies lists 11 strategies, but a strategy file may hold at most 10`

Each strategy has these fields:

| Field | Type | Required | Accepted values |
|---|---|---|---|
| `name` | text | yes | Unique across the file; not `unassigned` |
| `capital` | amount | yes | Above 0, at most 2 decimal places |
| `stocks` | list of stock symbols | yes | At least one well-formed symbol, no repeats; a coin is written `CRYPTO:<COIN>` (see [Crypto in a strategy](#crypto-in-a-strategy)) |
| `include_watchlist` | true or false | no | `true` or `false`; left out means `false` |
| `limits` | the strategy's own limits | yes | `max_holdings` at least; see [A strategy's own limits](#a-strategys-own-limits) |
| `runs` | list of times of day | no | 1 to 6 times written `HH:MM`, US Eastern, no repeats, none from 20:00 to 20:59; see [A strategy's own run times](#a-strategys-own-run-times) |
| `days` | text | no | `trading_days` (the default) or `every_day` for a strategy holding only coins; needs `runs` |
| `paper_only` | true or false | no | `true` keeps the strategy on paper in live mode; left out means `false` |
| `crypto_fees` | text | no | `exchange_standard` (the default), `exchange_reduced` or `market_maker` |
| `rules` | list of rules | yes | At least one rule |

- **`name`** identifies the strategy in signals, orders, errors and its book (see [Strategy books](#strategy-books)). `unassigned` is taken by the book of shares and cash no strategy owns. Errors: `strategies[1].name is missing`, `strategy name "example-trend" is used more than once`, `strategy name "unassigned" is reserved for the shares and cash no strategy owns; choose another name`.
- **`capital`** is the dollars the strategy starts with, such as `capital: "1000.00"`. It comes from the unassigned book's cash, so the account must hold that much cash that no strategy has been given (see [Strategy books](#strategy-books)). Changing it in the file moves no cash by itself: `sherwood fund-books` on the NAS moves the difference. Errors: `strategy "example-trend": capital is missing; give the dollars the strategy starts with, such as capital: "1000.00"`, `strategy "example-trend": capital is 0, but it must be greater than 0`.
- **`portfolio_share`** is no longer used. A file that still has it is refused with a message naming `capital`: `strategy "example-trend": portfolio_share is no longer used: each strategy is given a dollar amount at the start. Replace portfolio_share with capital, such as capital: "1000.00", the dollars it starts with from the unassigned cash`.
- **`stocks`** are the symbols this strategy may trade, written like the watchlist's. They do not need to be on the watchlist too. Errors: `strategy "example-trend": stocks is missing or empty`, `strategy "example-trend": stocks[0] is "aapl", which is not a stock symbol (…)`, `strategy "example-trend": stocks lists AAPL more than once`.
- **`include_watchlist`** turns on running this strategy's rules over the watchlist in force as well as its own `stocks`: the file's watchlist plus any stock added from AI Ideas (see [Adding a stock from AI Ideas](#adding-a-stock-from-ai-ideas)). Its own stocks come first and each watched stock is added once. It also widens a `momentum_ranking`, which then ranks the watched stocks alongside the strategy's own. Leave it out, or write `false`, and the strategy looks only at its own `stocks`. `sherwood check-strategy` prints a line for each strategy that sets it. The back-test runs such a strategy over the file's watchlist, since stocks added from the app live only in the database on the NAS.
- **`rules`** are the rules the strategy runs, described below. Error: `strategy "example-trend": rules is missing or empty`.

### A strategy's own limits

Each strategy's `limits` block holds the limits the risk check applies to it alone, against its own book. `max_holdings` is required; the others are optional, and a strategy that leaves one out takes the file's top-level value.

| Field | Kind | Required | Accepted values |
|---|---|---|---|
| `max_holdings` | whole number | yes | 1 to 50 |
| `max_order_value` | amount | no | Above 0, at most 2 decimal places |
| `max_stock_share` | share | no | Above 0, at most 1 |
| `max_orders_per_day` | whole number | no | 1 or more |
| `max_loss_from_peak` | share | no, if the top level sets it | Above 0, below 1 |
| `daily_loss_limit` | amount | no | Above 0, at most 2 decimal places |
| `max_sector_share` | share | no | Above 0, at most 1 |

```yaml
  - name: example-pullback
    limits:
      max_holdings: 5
      max_order_value: "50.00"
      max_loss_from_peak: 0.10
      daily_loss_limit: "20.00"
```

- **`max_holdings`** is the most stocks the strategy's book may hold after a buy fills, counting its open buys. The ceiling is 50 for every strategy, so the account holds at most 500. Errors: `strategy "example-trend": limits.max_holdings is missing; each strategy sets its own, from 1 to 50`, `strategy "example-trend": limits.max_holdings is 51, but it must be from 1 to 50`.
- **`max_loss_from_peak`** pauses the strategy. After each close sherwood values the strategy's book (its cash plus its shares at that close) and records its highest value; a strategy holding a coin is valued at 20:15 ET, every day, once the coin's day has closed. When the book falls this share below that peak, the strategy pauses: its buys are refused with the figures as the reason, its stops and other sells carry on, and you get a "A strategy paused" alert. Strategies, under Holdings, and the strategy's page show the pause; resume it from the strategy's page on an approval device, with a reason. A resume starts the peak again from the next close. Changing the strategy's capital moves the peak in proportion, so it is not taken for a loss.
- **`daily_loss_limit`** and **`max_sector_share`** work as at the top level, measured against this strategy's book alone. A strategy that stops for its daily loss stops alone. For a strategy holding only coins the day before is the calendar day before, and a coin bought since that day's close counts from the price paid.
- The `sectors` map, the watchlist, the limit price, the same-day rule, the stop switch and the market hours stay file-wide; a strategy cannot set them.

### A strategy's own run times

A strategy without `runs` is evaluated by the after-close job, and its orders go out at 09:35 ET the next trading day. With `runs` it runs on its own hours instead:

```yaml
  - name: example-evening
    runs: ["09:30", "16:00", "21:30"]
    days: trading_days
```

- **`runs`** lists one to six times of day, `HH:MM` in US Eastern time. At each, sherwood asks both price sources for a current price of every stock the strategy holds or watches, sends the orders due now that you approved or, with automatic orders on, did not decline, runs its rules with the checked price as the latest point, and proposes orders that go out at its next run. Outside the regular session (09:30 to 16:00) an order goes as an extended-hours limit order. A time from 21:00 on is in the overnight session and belongs to the next trading day, so `21:30` runs on Sunday evening for Monday, and not on Friday evening. The market pauses every day from 20:00 to 21:00, so a time then is refused. On a half day the market closes at 17:00, and a run from then until 21:00 is skipped. Twelve Data's free plan gives prices in the regular session only, so a run outside it finds the cross-check's price stale and makes no signals.
- **`days`** says which days the runs are held on. `trading_days`, the default, is the exchange's trading days. `every_day` is every calendar day, weekends and holidays included, for a strategy that holds only coins; a strategy holding any stock is refused it.

The errors:

- `strategy "example-evening": runs is empty; give one to 6 times of day, such as runs: ["09:30", "16:00"], or leave runs out for the after-close run`
- `strategy "example-evening": runs lists 7 times, but a strategy runs at most 6 times a day`
- `strategy "example-evening": runs[0] is "9:30", which is not a time of day written HH:MM in US Eastern time, such as "09:30"`
- `strategy "example-evening": runs lists 16:00 more than once`
- `strategy "example-evening": runs has 20:30 ET, when the market is closed: the stocks market pauses every day from 20:00 to 21:00 ET; choose a time the market is open`
- `strategy "example-evening": days is "weekdays"; give trading_days or every_day`
- `strategy "example-evening": days is "trading_days", but the strategy sets no runs; days says which days its runs are held on`
- `strategy "example-evening": days is every_day, but the stocks market is closed on weekends and exchange holidays; use trading_days`

### Crypto in a strategy

A strategy can hold coins beside stocks, ETFs and bond ETFs, or coins alone. Write a coin in `stocks` as `CRYPTO:` and its code. Prices are in US dollars, and the class is always crypto, so a coin needs no `asset_classes` or `sectors` entry: every coin counts under the `crypto` sector.

```yaml
  - name: example-overnight
    capital: "1000.00"
    stocks: [CRYPTO:BTC]
    runs: ["09:20", "09:25", "09:30", "15:50", "15:55", "16:00"]
    days: trading_days
    paper_only: true
    crypto_fees: exchange_standard
    limits:
      max_holdings: 1
    rules:
      - type: overnight_hold
        settings: {buy_at: "15:50", sell_at: "09:20"}
      - type: size_fixed_amount
        settings: {amount: "500.00"}
```

| Coin | Symbol | Quantity increment | Price increment |
|---|---|---|---|
| Bitcoin | `CRYPTO:BTC` | 0.00000001 | $0.01 |
| Ether | `CRYPTO:ETH` | 0.000001 | $0.01 |

- **The allowed coins** are the ones both free price sources price around the clock. Any other coin is refused at start.
- **`runs` is required.** A coin is priced and traded only at a strategy's own runs, never by the after-close job. A strategy holding only coins may set `days: every_day` to run on weekends and holidays too.
- **Same-day trades are allowed.** A coin may be bought and sold on one day; the risk check refuses that for a stock. A coin its stop sold is not bought back that day.
- **Quantities are fractional**, rounded down to the coin's quantity increment; limit prices round to its price increment.
- **No resting stop.** The broker holds no stop order for a coin. At each run, the strategy's stop rules are checked against the run's checked price; a coin below its stop gets a protective limit sell that goes out at that same run, with no approval, and fills at the next run. An ordinary sell of that coin due at the same run is called off, so the coins are sold once.
- **Daily closes** are the UTC calendar day. The crypto-close job at 20:15 ET every day fetches the day that has just closed from both sources, cross-checks it, and stores it; a held coin whose sources disagree halts trading, as a stock's does. The job then values every strategy and checks its `max_loss_from_peak`. When a source has no price for a coin yet, it tries once more at 22:00.
- **`paper_only: true`** keeps the strategy on the paper broker even in live mode. Its orders, cancels and look-ups go to the paper ledger, and reconciliation leaves its paper fills out when it compares with the broker. Sherwood refuses to start in live mode when a strategy holds a coin without it: `live mode: strategy "example-overnight" holds crypto, so it must set paper_only: true; crypto is traded on paper only`.
- **`crypto_fees`** says how the paper broker and the back-test charge a coin's fills, from the broker's crypto fee schedule. `exchange_standard`, the default, is exchange routing at the standard rate, which is what an API order pays. `exchange_reduced` is the reduced rate of a resting limit order. `market_maker` is the app's routing, a spread of about 0.95% a side. Exchange routing is tiered by the strategy's own trading in the 30 days before the fill:

| 30-day volume | Standard | Reduced |
|---|---|---|
| $0 to $10K | 0.95% | 0.50% |
| $10K to $50K | 0.75% | 0.35% |
| $50K to $250K | 0.25% | 0.125% |
| $250K to $500K | 0.15% | 0.075% |
| $500K to $1M | 0.125% | 0.06% |
| $1M to $5M | 0.10% | 0.04% |
| $5M to $10M | 0.04% | 0.02% |
| $10M to $25M | 0.03% | 0.01% |
| $25M and up | 0.03% | 0.00% |

The errors:

- `strategy "example-overnight": stocks[0] is CRYPTO:DOGE, which is not on sherwood's allowed coin list (CRYPTO:BTC, CRYPTO:ETH)`
- `strategy "example-overnight": it holds CRYPTO:BTC, so it must set runs: crypto is priced and traded only at a strategy's own runs, such as runs: ["09:25", "15:55"]`
- `strategy "example-overnight": crypto_fees is "cheap"; give exchange_standard, exchange_reduced, market_maker`
- `watchlist[0] is CRYPTO:BTC, a coin; the watchlist holds stocks only, so list a coin in a strategy's stocks`
- `asset_classes has CRYPTO:BTC, a coin; a CRYPTO: symbol is always crypto, so leave it out`
- `sectors has CRYPTO:BTC, a coin; every coin counts under the crypto sector, so leave it out`

### Strategy books

Each strategy keeps its own book inside the one broker account: its shares of each stock, at its own average cost, and its cash. The broker still sees one holding per stock. A strategy's rules see only its own book, its trims and exits sell only its own shares, its buys spend only its own cash, and each book keeps its own protective stop on each stock it holds. Reconciliation compares the broker with the sum of all the books.

Shares and cash that no strategy owns sit in the `unassigned` book. Everything recorded before books existed starts there, and so does every import from the broker. Unassigned shares get no rule signals, but they keep a protective stop.

**Capital.** The first after-close run with enough unassigned cash gives each new strategy its whole `capital`, taken from the unassigned cash. A strategy you add to the file later gets its own at the next run. When the unassigned cash is short of a strategy's capital, that strategy gets nothing, the log says so, and Settings' Strategies card shows it as waiting for its capital; each after-close run tries again, so depositing cash or selling unassigned stocks is enough. Sherwood still starts. The move is recorded in Settings' recent changes as `books.<strategy>.capital`.

**Assigning imported shares.** Move shares from the unassigned book to a strategy with `assign-holding` on the NAS. The shares keep their average cost. Leave out the share count to move every unassigned share of the stock. It sends no order and calls no broker.

```sh
docker exec -it sherwood sherwood assign-holding AAPL example-trend 10
```

```text
Moved 10 shares of AAPL from the unassigned book to example-trend.
example-trend now holds 10 shares of AAPL at an average cost of 150.00; 5 shares are still unassigned.
Recorded in the settings history. No order was sent and no broker was called.
```

It refuses, and records nothing, a strategy that is not in the strategy file and more shares than are unassigned.

**Changing a strategy's capital.** After you change a `capital` in the file and restart, run `fund-books` on the NAS. It moves only the difference between each strategy's capital in the file and the capital it has been given so far. A raised capital takes the difference from the unassigned cash whole, or nothing when the cash is short. A lowered capital gives the difference back, as far as the book's cash goes; the rest stays in its shares, and the line says how much. Gains and losses stay in the book: a strategy that has grown keeps its gains, and one that has lost is not topped up. The highest value `max_loss_from_peak` is measured from moves in proportion, so a book 5% below it stays 5% below it; a book left with nothing starts it again. Give-backs come first, then takes, in the file's order. It prints the moves and makes them only when you type `yes`.

```sh
docker exec -it sherwood sherwood fund-books
```

```text
The unassigned book has 3000.00 of cash.
example-trend: capital 1500.00, given 1000.00 so far. Takes 500.00 from the unassigned book (cash 1000.00 to 1500.00).
example-pullback: capital 500.00, given 500.00 so far. No move.
Type yes to make these moves:
```

It refuses when no cash has been recorded and when the books change between the plan and your `yes`. Each move is recorded in Settings' recent changes, as `books.<strategy>.capital`. The old `rebalance-books` command is refused with a message naming `fund-books`.

**Rebalancing between strategies.** Each strategy keeps its own money, so one that does well grows into a larger share of the whole. `rebalance` brings them back to the shares their capital gives them: four strategies with the same `capital` go back to 25% each. It happens once, when you run it, and never on its own.

```sh
docker exec -it sherwood sherwood rebalance
```

```text
The strategies are worth 1750.00 together, at the newest checked closes.
example-trend: worth 1400.00 (80%), its share is 1166.67. Gives 233.33: 100.00 of free cash now, the rest by selling:
  0.683762 of 6.666666 AAPL, about 133.33
example-pullback: worth 350.00 (20%), its share is 583.33. Takes 233.33.
The sells go out as orders after the next evening run, within each strategy's daily order limit, so they can take a few days.
Type yes to rebalance:
```

- **A strategy over its share** gives its free cash first. Only for the rest does it sell, and then the same part of every stock it holds. Cash that a waiting buy may still spend is not free.
- **The amounts and the shares to sell are fixed when you type `yes`.** Free cash moves at once. The sells are proposed at the next evening run and go the way every order does: the risk check, then your approval or your automatic orders. One that does not go out is proposed again the next evening. Their cash moves at the evening run after they fill.
- **A strategy under its share** uses the cash at its next signals. One that buys and holds never adds to a stock by itself, so the evening run proposes a top-up for each stock it holds, up to the size its sizing rule gives, spending no more than the rebalance brought in. It never buys back a stock that a stop has sold. One cut short by a partial fill or `max_order_value` carries on the next evening.
- **It ends by itself** when that is done. Selling has 14 days and topping up has 7 more, because the amounts are from the day you started. With whole shares, what is left can be worth less than one share, and a share that costs more than `max_order_value` cannot be sold at all; it then moves what it can and says how much. It also ends if the trading mode changes, or if a strategy it moves money for leaves the strategy file or, in live mode, becomes `paper_only`. Those changes need a restart, and starting sherwood declines its orders not yet sent, so none made on paper goes out with real money.

Run `rebalance` again to see how far it has got; the Strategies page says so too. `rebalance -stop` ends it: money already moved stays, and its orders not yet sent are declined. Only one runs at a time.

It refuses when a strategy has not been given its capital, or holds a stock with no checked price in the last 7 days. A strategy with its own `runs` gives free cash only. In live mode, a `paper_only` strategy takes no part. With real money, selling at a gain can be taxed.

Rebalanced cash is recorded in Settings' recent changes as `books.<strategy>.rebalanced`, apart from the strategy's capital, so `fund-books` never moves it back. Returns count it as money put in or taken out, and the highest value `max_loss_from_peak` is measured from moves with it in proportion.

**Paper cash without a broker.** In paper mode you can deposit cash to trade with instead of importing your real account. `paper-deposit` adds the amount to the account's cash, keeps the holdings and every strategy's book as they are, and puts the new cash in the unassigned book. It prints what it will record and records it only when you type `yes`.

```sh
docker exec -it sherwood sherwood paper-deposit 10000.00
```

```text
Paper deposit of 10000.00. The paper account's cash goes from 0.00 to 10000.00, and its 0 holdings stay as they are.
The cash lands in the unassigned book; the after-close run or fund-books gives each strategy its capital from it.
This is paper money. Live mode stays off until you import your real holdings and cash from the broker.
Type yes to record it:
```

The reading is recorded with the source `paper`, and Holdings says the figures were "deposited for paper trading". It refuses, and records nothing, in live mode, after anything has been imported from the broker, and for an amount that is not dollars above zero with at most two decimal places. The paper record's weeks start at the first deposit, as they would at a first import.

### `rules`

Each rule is one entry from sherwood's rule library together with its settings.

| Field | Type | Required | Accepted values |
|---|---|---|---|
| `type` | text | yes | One of the rule types below |
| `settings` | mapping of single values | no | Single values only; no lists or mappings |

The rule types are:

| `type` | What it does |
|---|---|
| `moving_average_cross` | Signals when a faster moving average crosses a slower one |
| `breakout` | Signals on a breakout above a recent high |
| `momentum_ranking` | Ranks stocks by momentum |
| `pullback` | Signals on a pullback within an uptrend |
| `fixed_stop` | A fixed stop-loss |
| `trailing_stop` | A trailing stop |
| `size_fixed_amount` | Sizes a position by a fixed amount |
| `size_by_risk` | Sizes a position by risk |
| `overnight_hold` | Buys and sells at set run times, such as overnight |
| `buy_and_hold` | Holds every stock on the strategy's list |
| `dividend_history` | Filters for a long record of dividends |
| `dividend_no_cut` | Filters out stocks that cut their dividend |
| `min_dividend_yield` | Filters for a least dividend yield |
| `max_payout_ratio` | Filters out stocks that pay out too much of their earnings |
| `max_pe` | Filters out stocks priced too high for their earnings |
| `min_return_on_equity` | Filters for a least return on equity |
| `max_debt_to_equity` | Filters out stocks with too much debt |
| `positive_free_cash_flow` | Filters for free cash flow in each recent year |
| `size_share_of_capital` | Sizes a position as a share of the strategy's capital |
| `trend_blend` | Holds more of one stock or fund as more of its trends point up, and sizes its own orders |

`settings` holds the rule's own settings, such as `fast_days: 20`. Each value is kept as the exact text you wrote, so a number never becomes a floating-point value. Which settings each rule type takes, the values each accepts and what each one means are in the [rule library reference](rule-library-and-back-tests). The loader confirms here that each setting is a single value, and sherwood then checks every rule's settings against the library before it starts.

- `strategy "example-trend": rules[0].type is missing`
- `strategy "example-trend": rules[0] has unknown rule type "moon_shot" (known types: [moving_average_cross breakout momentum_ranking pullback fixed_stop trailing_stop size_fixed_amount size_by_risk overnight_hold buy_and_hold dividend_history dividend_no_cut min_dividend_yield max_payout_ratio max_pe min_return_on_equity max_debt_to_equity positive_free_cash_flow size_share_of_capital trend_blend])`
- `line 24: expected a single value, not a list or a mapping`

## Related

- [Rule library and back-test reference](rule-library-and-back-tests) lists every rule type's settings and describes the back-tester.
- [Sherwood Design](../designs/sherwood) explains why the limits exist, how the risk check uses them, and why the broker login is kept apart.
- `settings.example.yaml`, `strategy.example.yaml` and `compose.example.yaml` at the repo root are commented examples with placeholder values.
