package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/alexherrero/sherwood/internal/feed"
	"github.com/alexherrero/sherwood/internal/rebalance"
)

// strategiesPage is the Strategies segment of Holdings: every strategy with
// what its book is worth, how it has done, its cash and its capital. Each row
// opens the strategy's own page.
type strategiesPage struct {
	Segments []activityFilter
	// Result is the outcome of a change to a strategy the file does not name,
	// which has no page of its own to say it on.
	Result *pushResult
	// Recorded is false until a book value has been recorded.
	Recorded bool
	AsOf     string
	// Rows are the strategy file's strategies in its order, then any other
	// book with a recorded value.
	Rows       []strategyEntry
	Unassigned strategyRow
	// Waiting says why a strategy never given its capital still waits, or is
	// "" when none does.
	Waiting string
	// Rebalance says how far a rebalance under way has got, or is "".
	Rebalance string
}

// strategyEntry is one strategy's row: its figures, and its capital and pause
// when the strategy file names it.
type strategyEntry struct {
	strategyRow
	Capital, Given, Waiting string
	PausedAt, PausedWhy     string
}

// loadStrategiesPage reads the strategies in one read transaction.
func loadStrategiesPage(s *Server, r *http.Request) (any, error) {
	ctx := r.Context()
	tx, err := s.store.Reader().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var d strategiesPage
	if d.Segments, err = holdingsSegments(ctx, tx, showStrategies); err != nil {
		return nil, err
	}
	if res, ok := strategyResults[r.URL.Query().Get(strategyField)]; ok {
		d.Result = &res
	}
	shown, err := s.shownPrices(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, end, err := s.strategyRows(ctx, tx, shown)
	if err != nil {
		return nil, err
	}
	if d.Recorded = !end.IsZero(); d.Recorded {
		d.AsOf = day(end)
	}
	views, err := s.loadStrategies(ctx, tx)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]strategyView, len(views))
	for _, v := range views {
		byName[v.Name] = v
	}
	last := len(rows) - 1
	for _, row := range rows[:last] {
		v := byName[row.Name]
		d.Rows = append(d.Rows, strategyEntry{strategyRow: row, Capital: v.Capital, Given: v.Given, Waiting: v.Waiting,
			PausedAt: v.PausedAt, PausedWhy: v.Paused})
		if v.Waiting != "" {
			d.Waiting = v.Waiting
		}
	}
	d.Unassigned = rows[last]
	d.Rebalance, err = rebalanceNote(ctx, tx)
	return d, err
}

// rebalanceNote says how far the rebalance under way has got, or "" when none
// is.
func rebalanceNote(ctx context.Context, tx *sql.Tx) (string, error) {
	st, err := rebalance.Current(ctx, tx)
	if errors.Is(err, rebalance.ErrNone) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	amount, moved := st.Totals()
	if !st.MovedAt.IsZero() {
		return fmt.Sprintf("%s has moved between your strategies since %s. Those that buy and hold are now buying more of what they own.",
			cents(moved), day(st.Started)), nil
	}
	return fmt.Sprintf("%s of %s has moved between your strategies since %s. The rest moves at the evening runs, as its sells fill",
		cents(moved), cents(amount), day(st.Started)) + ". Its sells are with your other orders.", nil
}

// showStrategies marks the Strategies segment, which has an address of its
// own, strategiesPath, rather than a show parameter.
const showStrategies = "strategies"

// holdingsSegments are the three parts of the Holdings tab, with show the one
// open.
func holdingsSegments(ctx context.Context, tx *sql.Tx, show string) ([]activityFilter, error) {
	candidates, err := feed.LatestCandidates(ctx, tx)
	if err != nil {
		return nil, err
	}
	ideas := "AI Ideas"
	if len(candidates) > 0 {
		ideas += " (" + strconv.Itoa(len(candidates)) + ")"
	}
	return []activityFilter{
		{Name: "My Stocks", Href: "/portfolio", Current: show == ""},
		{Name: "Strategies", Href: strategiesPath, Current: show == showStrategies},
		{Name: ideas, Href: ideasPath, Current: show == showIdeas},
	}, nil
}
