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
