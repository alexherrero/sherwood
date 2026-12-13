// Package holdingstest helps tests set up strategy books.
package holdingstest

import (
	"context"
	"database/sql"
	"testing"

	"github.com/alexherrero/sherwood/internal/holdings"
)

// Store is the part of the store Own uses.
type Store interface {
	Writer() *sql.DB
	Reader() *sql.DB
}

// Own moves every unassigned share and all the unassigned cash into
// strategy's book, and returns the snapshot and cash reading the books
// belong to. It is how a one-strategy test keeps the world it had before task
// 007's books: that strategy owns the whole account.
func Own(t testing.TB, s Store, strategy string) (holdings.Set, holdings.Cash) {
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
	if err := bk.WriteMoves(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	now, err := holdings.CurrentBooks(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	return now.Set, now.Cash
}
