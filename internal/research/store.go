package research

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/alexherrero/sherwood/internal/prices"
	"github.com/alexherrero/sherwood/internal/store"
)

// Querier is what the readers need: a *sql.DB or a *sql.Tx.
type Querier = prices.Querier

// Kinds of fetch recorded in research_status.
const (
	KindDividends = "dividends"
	KindSEC       = "sec"
)

// Load reads the stored research data of each symbol. Dividends and splits
// are read from source, the primary price source's name. A symbol with
// nothing stored still gets a Data.
func Load(ctx context.Context, q Querier, source string, symbols []string) (map[string]*Data, error) {
	out := make(map[string]*Data, len(symbols))
	for _, sym := range symbols {
		if _, done := out[sym]; done {
			continue
		}
		d, err := loadOne(ctx, q, source, sym)
		if err != nil {
			return nil, err
		}
		out[sym] = d
	}
	return out, nil
}

func loadOne(ctx context.Context, q Querier, source, sym string) (*Data, error) {
	d := &Data{Symbol: sym}
	err := each(ctx, q, func(r *sql.Rows) error {
		var date, amount string
		if err := r.Scan(&date, &amount); err != nil {
			return err
		}
		t, a, err := dayAndNumber(date, amount)
		d.Dividends = append(d.Dividends, Dividend{ExDate: t, Amount: a})
		return err
	}, `SELECT ex_date, amount FROM dividends WHERE symbol = ? AND source = ? ORDER BY ex_date`, sym, source)
	if err != nil {
		return nil, fmt.Errorf("research: reading %s's dividends: %w", sym, err)
	}
	err = each(ctx, q, func(r *sql.Rows) error {
		var date, factor string
		if err := r.Scan(&date, &factor); err != nil {
			return err
		}
		t, f, err := dayAndNumber(date, factor)
		d.Splits = append(d.Splits, Split{ExDate: t, Factor: f})
		return err
	}, `SELECT ex_date, factor FROM splits WHERE symbol = ? AND source = ? ORDER BY ex_date`, sym, source)
	if err != nil {
		return nil, fmt.Errorf("research: reading %s's splits: %w", sym, err)
	}
	var reach sql.NullString
	if d.Reach, reach, err = loadStatus(ctx, q, sym, KindDividends); err != nil {
		return nil, err
	}
	if d.SEC, _, err = loadStatus(ctx, q, sym, KindSEC); err != nil {
		return nil, err
	}
	if reach.Valid {
		if d.DividendsFrom, err = parseDay(reach.String); err != nil {
			return nil, fmt.Errorf("research: %s's reach date %q", sym, reach.String)
		}
	}
	// Without the long reach, DividendsFrom stays zero, so the dividend
	// filters fail: the daily fetches store dividends only from the day
	// this code first ran, and older bars say nothing about them.
	var cik int64
	var name string
	switch err := q.QueryRowContext(ctx, `SELECT cik, name FROM sec_companies WHERE symbol = ?`, sym).Scan(&cik, &name); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("research: reading %s's company: %w", sym, err)
	default:
		d.Company = &Company{CIK: cik, Name: name}
	}
	err = each(ctx, q, func(r *sql.Rows) error {
		var f Fact
		var start, end, value, filed string
		if err := r.Scan(&f.Concept, &f.Unit, &start, &end, &value, &f.Form, &filed); err != nil {
			return err
		}
		var err error
		if start != "" {
			if f.Start, err = parseDay(start); err != nil {
				return err
			}
		}
		if f.End, err = parseDay(end); err != nil {
			return err
		}
		if f.Filed, err = parseDay(filed); err != nil {
			return err
		}
		if f.Value, err = decimal.NewFromString(value); err != nil {
			return err
		}
		d.Facts = append(d.Facts, f)
		return nil
	}, `SELECT concept, unit, period_start, period_end, value, form, filed FROM sec_facts WHERE symbol = ?
	    ORDER BY concept, unit, period_start, period_end, filed`, sym)
	if err != nil {
		return nil, fmt.Errorf("research: reading %s's SEC facts: %w", sym, err)
	}
	return d, nil
}

func loadStatus(ctx context.Context, q Querier, sym, kind string) (Status, sql.NullString, error) {
	var s Status
	var checked string
	var stored, reach sql.NullString
	err := q.QueryRowContext(ctx, `SELECT outcome, detail, checked_at, stored_at, reach_from FROM research_status
	    WHERE symbol = ? AND kind = ?`, sym, kind).Scan(&s.Outcome, &s.Detail, &checked, &stored, &reach)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Status{}, sql.NullString{}, nil
	case err != nil:
		return Status{}, sql.NullString{}, fmt.Errorf("research: reading %s's %s status: %w", sym, kind, err)
	}
	if s.Checked, err = store.ParseTime(checked); err != nil {
		return Status{}, sql.NullString{}, err
	}
	if stored.Valid {
		if s.Stored, err = store.ParseTime(stored.String); err != nil {
			return Status{}, sql.NullString{}, err
		}
	}
	return s, reach, nil
}

func each(ctx context.Context, q Querier, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func dayAndNumber(date, number string) (time.Time, decimal.Decimal, error) {
	t, err := parseDay(date)
	if err != nil {
		return time.Time{}, decimal.Decimal{}, err
	}
	n, err := decimal.NewFromString(number)
	return t, n, err
}

// writeReach stores a stock's long dividend reach: every dividend and split
// in it, and the status with the date it reaches back to.
func writeReach(ctx context.Context, s *store.Store, sym, source string, from time.Time, actions []prices.Action, now time.Time) (err error) {
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("research: starting the write: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	at := store.FormatTime(now)
	// The response gives every dividend and split from from to now, so any
	// stored in that range that it does not give were corrected away.
	lo, hi := from.Format(time.DateOnly), now.Format(time.DateOnly)
	if _, err = tx.ExecContext(ctx, `DELETE FROM dividends WHERE symbol = ? AND source = ? AND ex_date >= ? AND ex_date <= ?`,
		sym, source, lo, hi); err != nil {
		return fmt.Errorf("research: clearing %s's dividends: %w", sym, err)
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM splits WHERE symbol = ? AND source = ? AND ex_date >= ? AND ex_date <= ?`,
		sym, source, lo, hi); err != nil {
		return fmt.Errorf("research: clearing %s's splits: %w", sym, err)
	}
	for _, a := range actions {
		day := a.Date.Format(time.DateOnly)
		if a.Dividend.IsPositive() {
			if _, err = tx.ExecContext(ctx, `INSERT INTO dividends (symbol, ex_date, amount, source, fetched_at)
			    VALUES (?, ?, ?, ?, ?) ON CONFLICT (symbol, ex_date, source) DO UPDATE SET
			    amount = excluded.amount, fetched_at = excluded.fetched_at`, sym, day, a.Dividend.String(), source, at); err != nil {
				return fmt.Errorf("research: storing %s's dividend of %s: %w", sym, day, err)
			}
		}
		if a.Split.IsPositive() && !a.Split.Equal(decimal.NewFromInt(1)) {
			if _, err = tx.ExecContext(ctx, `INSERT INTO splits (symbol, ex_date, factor, source, fetched_at)
			    VALUES (?, ?, ?, ?, ?) ON CONFLICT (symbol, ex_date, source) DO UPDATE SET
			    factor = excluded.factor, fetched_at = excluded.fetched_at`, sym, day, a.Split.String(), source, at); err != nil {
				return fmt.Errorf("research: storing %s's split of %s: %w", sym, day, err)
			}
		}
	}
	if err = setStatus(ctx, tx, sym, KindDividends, Stored, "", now, from.Format(time.DateOnly)); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("research: committing %s's dividends: %w", sym, err)
	}
	return nil
}

// writeFacts replaces a company's stored facts and records the fetch.
func writeFacts(ctx context.Context, s *store.Store, sym string, c Company, facts []Fact, now time.Time) (err error) {
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("research: starting the write: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `DELETE FROM sec_companies WHERE symbol = ?`, sym); err != nil {
		return fmt.Errorf("research: clearing %s's facts: %w", sym, err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO sec_companies (symbol, cik, name) VALUES (?, ?, ?)`, sym, c.CIK, c.Name); err != nil {
		return fmt.Errorf("research: storing %s's company: %w", sym, err)
	}
	for _, f := range facts {
		start := ""
		if !f.Start.IsZero() {
			start = f.Start.Format(time.DateOnly)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO sec_facts (symbol, concept, unit, period_start, period_end, value, form, filed)
		    VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			sym, f.Concept, f.Unit, start, f.End.Format(time.DateOnly), f.Value.String(), f.Form, f.Filed.Format(time.DateOnly)); err != nil {
			return fmt.Errorf("research: storing %s's %s: %w", sym, f.Concept, err)
		}
	}
	if err = setStatus(ctx, tx, sym, KindSEC, Stored, "", now, ""); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("research: committing %s's facts: %w", sym, err)
	}
	return nil
}

// recordStatus records a fetch that stored nothing: not covered or failed.
// Data stored earlier stands.
func recordStatus(ctx context.Context, s *store.Store, sym, kind, outcome, detail string, now time.Time) error {
	if len(detail) > 500 {
		detail = detail[:497] + "..."
	}
	_, err := s.Writer().ExecContext(ctx, `INSERT INTO research_status (symbol, kind, outcome, detail, checked_at, stored_at, reach_from)
	    VALUES (?, ?, ?, ?, ?, NULL, NULL) ON CONFLICT (symbol, kind) DO UPDATE SET
	    outcome = excluded.outcome, detail = excluded.detail, checked_at = excluded.checked_at`,
		sym, kind, outcome, detail, store.FormatTime(now))
	if err != nil {
		return fmt.Errorf("research: recording %s's %s fetch: %w", sym, kind, err)
	}
	return nil
}

func setStatus(ctx context.Context, tx *sql.Tx, sym, kind, outcome, detail string, now time.Time, reach string) error {
	at := store.FormatTime(now)
	var reachArg any
	if reach != "" {
		reachArg = reach
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO research_status (symbol, kind, outcome, detail, checked_at, stored_at, reach_from)
	    VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (symbol, kind) DO UPDATE SET
	    outcome = excluded.outcome, detail = excluded.detail, checked_at = excluded.checked_at,
	    stored_at = excluded.stored_at, reach_from = COALESCE(excluded.reach_from, research_status.reach_from)`,
		sym, kind, outcome, detail, at, at, reachArg)
	if err != nil {
		return fmt.Errorf("research: recording %s's %s fetch: %w", sym, kind, err)
	}
	return nil
}
