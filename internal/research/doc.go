// Package research keeps each tracked stock's research data: its dividends
// and splits, and its company's facts from SEC filings. It fetches them,
// stores them, works out the figures the app shows and the filter rules
// read, and builds each stock's rules.Research for a trading date.
//
// Sources, both free:
//
//   - Dividends and splits come from Tiingo's daily prices, the primary
//     price source. The after-close fetch records the ones in its window
//     (package prices); Refresher reaches back once per stock for a long
//     record, with one request.
//   - Company facts come from the SEC's XBRL company-facts API, with the
//     contact the settings file names as the User-Agent the SEC asks for,
//     and at most a few requests a second. An ETF, a fund or a foreign
//     filer has none.
//
// Point in time: every figure is worked out as of a date from only the
// facts filed by then, and every dividend from only those gone ex by then,
// so the back-test sees what was known on each past day and a restatement
// counts only from the day it was filed.
//
// Research data has one source each, and only ever holds a buy back
// (through a filter rule): missing data fails the filter, so nothing here
// can make or allow a trade on data sherwood does not have.
package research
