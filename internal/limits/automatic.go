package limits

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/store"
)

// Automatic orders: your standing approval. While it is on, an order that
// waits for you goes out at its send unless you have declined it; while it is
// off, an order you have not approved expires. The execution layer reads it
// as each order's send comes, and the risk check runs on every order either
// way.
//
// Paper and live are separate settings, each a row in settings_changes. Paper
// is on until you turn it off. Live is off until you turn it on, and that
// lapses when the mode changes, as the confirmation of live mode does: going
// live is a fresh decision.

// The settings_changes rows, whose new_value is "on" or "off".
const (
	AutomaticPaper = "orders.automatic.paper"
	AutomaticLive  = "orders.automatic.live"
)

const (
	automaticOn  = "on"
	automaticOff = "off"
)

// ErrNoMode means the mode is neither paper nor live.
var ErrNoMode = errors.New("limits: the mode is neither paper nor live")

// AutomaticModes is the standing approval for each kind of trading.
type AutomaticModes struct {
	Paper, Live bool
}

// ReadAutomatic reads the standing approval.
func ReadAutomatic(ctx context.Context, q Querier) (AutomaticModes, error) {
	m := AutomaticModes{Paper: true}
	p, ok, err := newestRow(ctx, q, AutomaticPaper)
	if err != nil {
		return AutomaticModes{}, err
	}
	if ok {
		m.Paper = p.value == automaticOn
	}
	l, ok, err := newestRow(ctx, q, AutomaticLive)
	if err != nil || !ok || l.value != automaticOn {
		return m, err
	}
	mode, ok, err := newestRow(ctx, q, ModeSetting)
	if err != nil {
		return AutomaticModes{}, err
	}
	m.Live = ok && mode.value == string(config.ModeLive) && l.id > mode.id
	return m, nil
}

// For reports whether strategy's orders go out on the standing approval in
// mode. A paper_only strategy trades on paper in live mode too, so it keeps
// the paper setting.
func (m AutomaticModes) For(s *config.Strategy, mode config.Mode, strategy string) bool {
	if mode != config.ModeLive {
		return m.Paper
	}
	for _, def := range s.Strategies {
		if def.Name == strategy && def.PaperOnly {
			return m.Paper
		}
	}
	return m.Live
}

// SetAutomatic turns the standing approval for mode on or off, from the phone
// app. It reports false when it was already so, and then writes nothing.
func SetAutomatic(ctx context.Context, st *store.Store, mode config.Mode, on bool, at time.Time) (bool, error) {
	setting := map[config.Mode]string{config.ModePaper: AutomaticPaper, config.ModeLive: AutomaticLive}[mode]
	if setting == "" {
		return false, fmt.Errorf("%w: %q", ErrNoMode, mode)
	}
	words := map[bool]string{true: automaticOn, false: automaticOff}
	var wrote bool
	err := write(ctx, st, func(tx *sql.Tx) error {
		m, err := ReadAutomatic(ctx, tx)
		if err != nil {
			return err
		}
		was := m.Paper
		if mode == config.ModeLive {
			was = m.Live
		}
		if was == on {
			return nil
		}
		wrote = true
		return RecordChange(ctx, tx, at, setting, words[was], words[on], Phone)
	})
	return wrote && err == nil, err
}
