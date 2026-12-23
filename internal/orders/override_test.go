package orders

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alexherrero/sherwood/internal/signals"
	"github.com/alexherrero/sherwood/internal/store"
)

func changed(s *store.Store, o Order, c Change) (Order, error) {
	c.At, c.Reason = o.Updated.Add(time.Minute), "made up"
	err := Update(context.Background(), s, func(tx *sql.Tx) error {
		var err error
		o, err = Move(context.Background(), tx, o.ID, c)
		return err
	})
	return o, err
}

// An override comes only with your own approval, stays through the send, and
// goes when the order is declined.
func TestAnOverrideLastsAsLongAsItsApproval(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	limits := []string{"Orders in one day", "Value of one order"}
	stored := func(o Order) []string {
		t.Helper()
		got, err := Get(ctx, s.Reader(), o.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Overrides
	}
	o, err := changed(s, create(t, s, newOrder(signals.KindBuy, 1)), Change{To: AwaitingApproval, Actor: Risk})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Change{
		{To: Approved, Actor: Automatic, Overrides: limits},
		{To: Declined, Actor: Operator, Overrides: limits},
		{To: Approved, Actor: Operator, Overrides: []string{"two\nlines"}},
	} {
		if _, err := changed(s, o, c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want ErrInvalid", c, err)
		}
	}
	if o, err = changed(s, o, Change{To: Approved, Actor: Operator, Overrides: limits}); err != nil {
		t.Fatal(err)
	}
	if got := stored(o); !slices.Equal(got, limits) {
		t.Fatalf("overrides %q, want %q", got, limits)
	}
	sent, err := changed(s, o, Change{To: Submitted, Actor: Execution})
	if err != nil || !slices.Equal(stored(sent), limits) || !slices.Equal(sent.Overrides, limits) {
		t.Errorf("after the send %q, %v", stored(sent), err)
	}

	o, err = changed(s, create(t, s, newOrder(signals.KindBuy, 2)), Change{To: AwaitingApproval, Actor: Risk})
	if err != nil {
		t.Fatal(err)
	}
	if o, err = changed(s, o, Change{To: Approved, Actor: Operator, Overrides: limits}); err != nil {
		t.Fatal(err)
	}
	if o, err = changed(s, o, Change{To: Declined, Actor: Operator}); err != nil || len(stored(o)) != 0 {
		t.Errorf("after a decline %q, %v", stored(o), err)
	}
}

// Only an order refused as it was proposed comes back, to waiting, and its
// history still replays.
func TestReopenTakesOnlyWhatWasRefusedAtProposal(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	reopen := func(o Order) (Order, error) {
		err := Update(ctx, s, func(tx *sql.Tx) error {
			var err error
			o, err = Reopen(ctx, tx, o.ID, "made up", o.Updated.Add(time.Minute))
			return err
		})
		return o, err
	}
	refused, err := changed(s, create(t, s, newOrder(signals.KindBuy, 1)), Change{To: Blocked, Actor: Risk})
	if err != nil {
		t.Fatal(err)
	}
	if refused, err = reopen(refused); err != nil || refused.State != AwaitingApproval {
		t.Fatalf("%s, %v", refused.State, err)
	}
	hist, err := History(ctx, s.Reader(), refused.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Replay(refused.Kind, hist); err != nil || got != AwaitingApproval {
		t.Errorf("replay = %s, %v", got, err)
	}

	atSend := create(t, s, newOrder(signals.KindBuy, 2))
	for _, c := range []Change{{To: AwaitingApproval, Actor: Risk}, {To: Approved, Actor: Operator}, {To: Blocked, Actor: Risk}} {
		if atSend, err = changed(s, atSend, c); err != nil {
			t.Fatal(err)
		}
	}
	stop, err := changed(s, create(t, s, newOrder(signals.KindStopSell, 3)), Change{To: Blocked, Actor: Risk})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []Order{atSend, stop, refused} {
		if _, err := reopen(o); !errors.Is(err, ErrNotRefused) {
			t.Errorf("order %d (%s): %v, want ErrNotRefused", o.ID, o.State, err)
		}
	}
}
