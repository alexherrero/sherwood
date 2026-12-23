package limits

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
)

func TestAutomaticOrdersArePaperOnLiveOff(t *testing.T) {
	ctx := context.Background()
	st, s, at := goLive(t)
	read := func() AutomaticModes {
		t.Helper()
		m, err := ReadAutomatic(ctx, st.Reader())
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if got := read(); got != (AutomaticModes{Paper: true}) {
		t.Fatalf("with nothing recorded %+v, want paper on and live off", got)
	}

	// Turning live on changes live alone, once.
	for i, want := range []bool{true, false} {
		if wrote, err := SetAutomatic(ctx, st, config.ModeLive, true, at); err != nil || wrote != want {
			t.Fatalf("SetAutomatic %d = %v, %v", i, wrote, err)
		}
	}
	if got := read(); got != (AutomaticModes{Paper: true, Live: true}) {
		t.Errorf("after turning live on %+v", got)
	}
	changes, err := History(ctx, st.Reader(), 1)
	if err != nil || len(changes) != 1 || changes[0].Setting != AutomaticLive || changes[0].New != "on" || changes[0].Source != Phone {
		t.Errorf("history %+v, %v", changes, err)
	}

	// Live lapses when the mode changes and does not come back with it.
	recordMode(t, st, config.ModePaper, at.Add(time.Hour))
	recordMode(t, st, config.ModeLive, at.Add(2*time.Hour))
	if got := read(); got.Live {
		t.Error("live automatic orders outlived a change of mode")
	}

	if _, err := SetAutomatic(ctx, st, config.ModePaper, false, at); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Paper {
		t.Error("paper stayed on")
	}
	if _, err := SetAutomatic(ctx, st, "nonsense", true, at); !errors.Is(err, ErrNoMode) {
		t.Errorf("a strange mode: %v", err)
	}

	// A paper_only strategy keeps the paper setting in live mode.
	name := s.Strategies[0].Name
	m := AutomaticModes{Paper: true}
	if m.For(s, config.ModeLive, name) || !m.For(s, config.ModePaper, name) {
		t.Error("the mode picks the wrong setting")
	}
	s.Strategies[0].PaperOnly = true
	if !m.For(s, config.ModeLive, name) {
		t.Error("a paper_only strategy waits in live mode")
	}
}
