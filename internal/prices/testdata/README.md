# Price source fixtures

Every file here is hand-written in the shape each source's public
documentation describes. The prices, volumes and dates are made up; none of
it was downloaded from a source.

- `tiingo_daily.json`: Tiingo's end-of-day prices array, with a two-for-one
  split taking effect on the last date.
- `tiingo_not_found.json`: the body Tiingo sends with a 404 for an unknown
  ticker.
- `twelvedata_daily.json`: Twelve Data's daily time series, oldest first.
- `twelvedata_no_data.json`: Twelve Data's error answer when it has no bars
  for the dates asked.
- `twelvedata_bad_key.json`: its answer when the API key is missing or wrong.
- `twelvedata_limit.json`: its answer once the per-minute or daily request
  limit is reached.
- `tiingo_quote.json`: Tiingo's 24x5 consolidated snapshot for one ticker,
  with tngoLast and its timestamp.
- `tiingo_quote_unpublished.json`: the same snapshot before the feed has
  published a current price (tngoLast null).
- `twelvedata_quote.json`: Twelve Data's quote answer at a one-minute
  interval, with the latest bar's close and its Unix time.
- `tiingo_crypto_daily.json`: Tiingo's crypto prices answer at a one-day
  resample frequency for one coin pair, each bar dated 00:00 UTC.
- `tiingo_crypto_quote.json`: the same endpoint at one-minute bars, whose
  latest close is a coin's current price.
- `twelvedata_crypto_daily.json`: Twelve Data's daily time series for a
  coin pair asked in UTC, with no volume column.
- `twelvedata_crypto_quote.json`: Twelve Data's quote answer for a coin
  pair at a one-minute interval.

The crypto fixtures are written for BTC; the tests serve the same shapes for
every other coin on the allowed list by swapping the pair's names.
