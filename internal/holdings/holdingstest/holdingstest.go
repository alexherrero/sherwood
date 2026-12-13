// Package holdingstest helps tests set up strategy books.
package holdingstest

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/holdings"
)

// Writer is the part of the store Own writes through.
type Writer interface {
	Writer() *sql.DB
}

// Own moves every unassigned share and all the unassigned cash into
// strategy's book, as of at, and returns the snapshot and cash reading it
// wrote. It is how a one-strategy test keeps the world it had before task
// 007's books: that strategy owns the whole account.
func Own(t testing.TB, s Writer, strategy string, at time.Time) (holdings.Set, holdings.Cash) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.Writer().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	bk, err := holdings.ReadBook(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	b := bk.Books()
	for _, h := range b.Holdings(holdings.Unassigned) {
		if err := bk.Assign(strategy, h.Symbol, h.Quantity); err != nil {
			t.Fatal(err)
		}
	}
	if c := b.CashOf(holdings.Unassigned); c.IsPositive() {
		if err := bk.MoveCash(holdings.Unassigned, strategy, c); err != nil {
			t.Fatal(err)
		}
	}
	set, cash, err := bk.Write(ctx, tx, holdings.SourceFills, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return set, cash
}
