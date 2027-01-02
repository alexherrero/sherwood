package web

import (
	"testing"

	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

// The Strategies page says how far a rebalance under way has got, and nothing
// once it has ended. Every name and amount is made up.
func TestStrategiesPageSaysARebalanceIsUnderWay(t *testing.T) {
	f := newFixture(t)
	wantNotIn(t, f.page(strategiesPath), "A rebalance is under way")
	now := store.FormatTime(f.clock.Now())
	do := func(q string, args ...any) {
		t.Helper()
		if _, err := f.store.Writer().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	do(`INSERT INTO rebalances (mode, started_at) VALUES ('paper', ?)`, now)
	do(`INSERT INTO rebalance_books VALUES (1, 'made-up-steady', '-600.00', '-100.00'), (1, 'made-up-swing', '600.00', '100.00')`)
	wantIn(t, f.page(strategiesPath), "A rebalance is under way", "$100.00 of $600.00 has moved between your strategies")
	do(`UPDATE rebalances SET moved_at = ?`, now)
	wantIn(t, f.page(strategiesPath), "buying more of what they own")
	do(`UPDATE rebalances SET ended_at = ?, outcome = 'finished'`, now)
	wantNotIn(t, f.page(strategiesPath), "A rebalance is under way")
}

func TestPlainWhyForARebalance(t *testing.T) {
	got := plainWhy(signals.KindTrim, "rebalance: sells part of this holding to move money to your other strategies; 1 of 4 shares")
	if want := "Sells part of this holding to move money to your other strategies."; got != want {
		t.Errorf("plainWhy = %q, want %q", got, want)
	}
}
