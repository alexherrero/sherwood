package orders

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/alexherrero/sherwood/internal/signals"
)

// Only your own decline can be taken back, to waiting and never to approved;
// expiry's and the stop switch's stand.
func TestRestoreTakesBackOnlyYourDecline(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	for i, tc := range []struct {
		actor Actor
		ok    bool
	}{{Operator, true}, {Expiry, false}, {StopSwitch, false}} {
		var got Order
		err := Update(ctx, s, func(tx *sql.Tx) error {
			o, _, err := Create(ctx, tx, newOrder(signals.KindBuy, i), Proposer, t0)
			if err != nil {
				return err
			}
			for _, c := range []Change{{To: AwaitingApproval, Actor: Risk}, {To: Declined, Actor: tc.actor}} {
				c.Reason, c.At = "test", t0
				if o, err = Move(ctx, tx, o.ID, c); err != nil {
					return err
				}
			}
			if _, err := Move(ctx, tx, o.ID, Change{To: AwaitingApproval, Actor: Operator, Reason: "test", At: t0}); !errors.Is(err, ErrIllegalTransition) {
				t.Errorf("Move out of declined = %v", err)
			}
			got = o
			if o, err = Restore(ctx, tx, o.ID, "test", t0); err == nil {
				got = o
			}
			if (err == nil) != tc.ok || (!tc.ok && !errors.Is(err, ErrNotYours)) {
				t.Errorf("%s: Restore = %v", tc.actor, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		hist, err := History(ctx, s.Reader(), got.ID)
		if err != nil {
			t.Fatal(err)
		}
		if st, err := Replay(got.Kind, hist); err != nil || st != got.State {
			t.Errorf("%s: Replay = %s, %v; the order is %s", tc.actor, st, err, got.State)
		}
	}
}
