package limits

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
)

// PaperOnlySetting is the settings_changes row that records which strategies
// the strategy file keeps on paper in live mode (paper_only): new_value is a
// JSON list of their names, sorted, and the source is nas. A start compares
// the file with it to see whose orders would now go to another broker.
const PaperOnlySetting = "paper_only"

// RecordedMode is the newest recorded mode and when it was recorded; ok is
// false when none is.
func RecordedMode(ctx context.Context, q Querier) (mode config.Mode, since time.Time, ok bool, err error) {
	r, ok, err := newestRow(ctx, q, ModeSetting)
	return config.Mode(r.value), r.at, ok, err
}

// RecordedPaperOnly is the strategies newest recorded as paper_only; ok is
// false when none of the starts so far recorded them.
func RecordedPaperOnly(ctx context.Context, q Querier) (names map[string]bool, ok bool, err error) {
	r, ok, err := newestRow(ctx, q, PaperOnlySetting)
	if err != nil || !ok {
		return nil, false, err
	}
	var list []string
	if err := json.Unmarshal([]byte(r.value), &list); err != nil {
		return nil, false, fmt.Errorf("%w: change %d: %w", ErrCorrupt, r.id, err)
	}
	names = map[string]bool{}
	for _, n := range list {
		names[n] = true
	}
	return names, true, nil
}

// RecordPaperOnly records the strategies s keeps on paper, when they are not
// the ones newest recorded, inside the caller's transaction.
func RecordPaperOnly(ctx context.Context, tx *sql.Tx, s *config.Strategy, at time.Time) error {
	list := []string{}
	for _, def := range s.Strategies {
		if def.PaperOnly {
			list = append(list, def.Name)
		}
	}
	slices.Sort(list)
	b, err := json.Marshal(list)
	if err != nil {
		return fmt.Errorf("limits: recording %s: %w", PaperOnlySetting, err)
	}
	prev, _, err := newest(ctx, tx, PaperOnlySetting, "")
	if err != nil || prev == string(b) {
		return err
	}
	_, err = insert(ctx, tx, at, PaperOnlySetting, prev, string(b), NAS)
	return err
}
