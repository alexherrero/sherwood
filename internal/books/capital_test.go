package books

import (
	"context"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/money"
)

// Every strategy and amount here is made up.

func usds(texts ...string) []money.Money {
	out := make([]money.Money, len(texts))
	for i, s := range texts {
		out[i] = usd(s)
	}
	return out
}

func TestAChainLeavesOutCapital(t *testing.T) {
	for _, c := range []struct {
		name          string
		values, moved []money.Money
		// returned is the last return, in hundredths of a percent, made the
		// dollars gained, and worst the worst drop.
		returned    int64
		made, worst string
	}{
		{"nothing in it at first", usds("0", "0", "100", "110"), usds("0", "0", "100", "0"), 1000, "10", "0"},
		{"no move", usds("100", "120", "90"), usds("0", "0", "0"), -1000, "-10", "0.25"},
		{"a move the first value counts already", usds("100", "110"), usds("100", "0"), 1000, "10", "0"},
		{"in and out again", usds("100", "150", "100"), usds("0", "50", "-50"), 0, "0", "0"},
		// Up a tenth on 100, then down a tenth on 1,110: dollars and percent
		// part ways.
		{"a loss on more money than the gain", usds("100", "110", "999"), usds("0", "0", "1000"), -100, "-101", "0.1"},
		{"emptied after a loss", usds("100", "80", "0"), usds("0", "0", "-80"), -2000, "-20", "0.2"},
		{"emptied, then given money again", usds("100", "80", "0", "0", "50", "55"), usds("0", "0", "-80", "0", "50", "0"), -1200, "-15", "0.2"},
		{"a cent left behind", usds("100", "120", "0.01", "0.02"), usds("0", "0", "-120", "0"), 14000, "20.02", "0"},
		{"lost everything", usds("100", "0"), usds("0", "0"), -10000, "-100", "1"},
		{"lost everything, then given money", usds("100", "0", "50", "60"), usds("0", "0", "50", "0"), 2000, "-90", "1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var chain Chain
			var ys []Yield
			into := usd("0")
			for i, v := range c.values {
				into = into.Add(c.moved[i])
				ys = append(ys, chain.Add(v, into))
			}
			last := ys[len(ys)-1]
			ret := last.Value.Decimal().Div(last.Base.Decimal()).Shift(4).Round(0).IntPart() - 10000
			if ret != c.returned {
				t.Errorf("returned %d hundredths of a percent, want %d", ret, c.returned)
			}
			if got := c.values[len(c.values)-1].Sub(last.Put); !got.Equal(usd(c.made)) {
				t.Errorf("made %s, want %s", got, c.made)
			}
			if got := WorstDrop(ys).Round(8); !got.Equal(usd(c.worst).Decimal()) {
				t.Errorf("worst drop %s, want %s", got, c.worst)
			}
		})
	}
	if got := WorstDrop(nil); !got.IsZero() {
		t.Errorf("no values drop %s", got)
	}
}

func TestCapitalMovesAreReadWithTheReadingTheyRewrote(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	f := pauseFile()
	record(t, s, "2000.00") // read at t0
	if _, err := FundNew(ctx, s, f, t0); err != nil {
		t.Fatal(err)
	}
	f.Strategies[0].Capital = usd("300.00")
	fund(t, s, f, t0.Add(30*time.Second))
	spend(t, s, "swing", "10.00") // a reading after that move
	f.Strategies[0].Capital = usd("700.00")
	fund(t, s, f, t0.Add(time.Hour))

	ms, err := ReadCapitalMoves(ctx, s.Reader())
	if err != nil {
		t.Fatal(err)
	}
	b := current(t, s)
	want := []struct {
		strategy, amount string
		first            bool
		at, since        time.Time
	}{
		{"steady", "500.00", true, t0, t0},
		{"swing", ms[1].Amount.String(), true, t0, t0},
		{"steady", "-200.00", false, t0.Add(30 * time.Second), t0},
		{"steady", "400.00", false, t0.Add(time.Hour), b.Cash.AsOf},
	}
	if len(ms) != len(want) {
		t.Fatalf("moves %+v, want %d", ms, len(want))
	}
	if !b.Cash.AsOf.After(t0) {
		t.Fatalf("the later reading is as of %s", b.Cash.AsOf)
	}
	for i, w := range want {
		m := ms[i]
		if m.Strategy != w.strategy || !m.Amount.Equal(usd(w.amount)) || m.First != w.first || !m.At.Equal(w.at) || !m.Since.Equal(w.since) {
			t.Errorf("move %d = %+v, want %+v", i, m, w)
		}
	}
	if got := ms.Into("steady", nil); !got.Equal(usd("200.00")) {
		t.Errorf("steady was given %s after its first funding, want 200.00", got)
	}
	// The unassigned book has the other side of every move.
	if got := ms.Into(holdings.Unassigned, nil); !got.Equal(b.CashOf(holdings.Unassigned).Sub(usd("2000.00"))) {
		t.Errorf("unassigned was given %s, and holds %s of 2000.00", got, b.CashOf(holdings.Unassigned))
	}
}

// A crypto-close run that starts late reads the books as they stood at its
// own time, so it counts a move only when that reading's books do.
func TestARecordedValueCountsWhatItsRunRead(t *testing.T) {
	day := time.Date(2026, 11, 16, 0, 0, 0, 0, clock.Eastern)
	at := func(hour, minute int) time.Time { return time.Date(2026, 11, 16, hour, minute, 0, 0, clock.Eastern) }
	for _, c := range []struct {
		name            string
		run             string
		ran, moved, was time.Time // was: the reading the move rewrote
		counts          bool
	}{
		{"moved before", "after-close", at(16, 30), at(12, 0), at(9, 0), true},
		{"moved in the same run", "after-close", at(16, 30), at(16, 30), at(9, 0), true},
		{"moved after", "after-close", at(16, 30), at(16, 31), at(9, 0), false},
		{"a late run reads the books now", "after-close", at(23, 0), at(22, 45), at(22, 40), true},
		{"moved after a late coin run's time, in the books it read", CryptoCloseJob, at(23, 0), at(22, 45), at(9, 0), true},
		{"moved after a late coin run's time, in later books", CryptoCloseJob, at(23, 0), at(22, 45), at(20, 30), false},
		{"the second try's own time", CryptoCloseRetryJob, at(23, 0), at(22, 45), at(20, 30), true},
	} {
		v := Value{Strategy: "steady", Date: day, Run: c.run, At: c.ran}
		if got := v.Counts(CapitalMove{Strategy: "steady", Amount: usd("1"), At: c.moved, Since: c.was}); got != c.counts {
			t.Errorf("%s: counts = %v, want %v", c.name, got, c.counts)
		}
	}
}
