package web

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/limits"
)

// Settings lists each strategy in the strategy file with its own limits in
// force and whether it is paused. A strategy pauses when its book falls its
// max_loss_from_peak below its highest value; only you resume it, here, on an
// approval device, with a reason.
const (
	resumePath = "/settings/strategies/resume"
	// The resume form's fields: which strategy, and why (reasonField, as
	// for the stop switch's reset).
	strategyField = "strategy"
)

// strategyResults are the words Settings shows after a strategy action,
// picked by the ?strategy= value.
var strategyResults = map[string]pushResult{
	"resumed": {Class: "notice--info", Title: "The strategy is resumed.",
		Body: "Its buys are checked as usual from now on, and its peak starts again from the next close. The resume is recorded with your reason."},
	"notpaused": {Class: "notice--info", Title: "Nothing was changed.", Body: "That strategy is not paused."},
	"noreason": {Class: "notice--warning", Title: "The strategy was not resumed.",
		Body: "A resume needs a reason, of at most 500 characters."},
}

// strategyView is one strategy's limits and pause.
type strategyView struct {
	Name string
	// Limits are the strategy's limits in force, in words.
	Limits []otherView
	// Paused is the pause's reason, or "" when the strategy is not paused;
	// PausedAt says when.
	Paused   string
	PausedAt string
}

// loadStrategies reads each strategy's limits under top, the top-level
// limits in force, and the pauses.
func (s *Server) loadStrategies(ctx context.Context, tx *sql.Tx, top config.Limits) ([]strategyView, error) {
	paused, err := books.Paused(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := make([]strategyView, 0, len(s.strategy.Strategies))
	for _, def := range s.strategy.Strategies {
		l := def.Limits.Under(top)
		from := func(name string) string {
			if slices.Contains(l.Own, name) {
				return ""
			}
			return ", from the top-level limits"
		}
		v := strategyView{Name: def.Name, Limits: []otherView{
			{"Most holdings", strconv.Itoa(min(l.MaxHoldings, config.MaxHoldings))},
			{"Largest order", limitWords(limits.Amount, l.MaxOrderValue.String()) + from("max_order_value")},
			{"Largest share of its book in one stock", limitWords(limits.Share, l.MaxStockShare.String()) + from("max_stock_share")},
			{"Most orders a day", strconv.Itoa(l.MaxOrdersPerDay) + from("max_orders_per_day")},
			{"Pauses after a fall from its peak of", limitWords(limits.ShareBelowOne, l.MaxLossFromPeak.String()) + from("max_loss_from_peak")},
		}}
		if p, ok := paused[def.Name]; ok {
			v.Paused, v.PausedAt = p.Reason, when(p.At)
		}
		out = append(out, v)
	}
	return out, nil
}

// mountStrategies registers the resume action, limited to the approval
// devices like every other change to trading.
func (s *Server) mountStrategies() {
	s.HandleChange(resumePath, http.HandlerFunc(s.resume), ApprovalDevicesOnly)
}

func backToStrategies(w http.ResponseWriter, r *http.Request, result string) {
	http.Redirect(w, r, settingsPath+"?strategy="+result+"#strategies", http.StatusSeeOther)
}

// resume ends a strategy's pause with your reason.
func (s *Server) resume(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostForm.Get(strategyField))
	err := books.Resume(r.Context(), s.store, name, r.PostForm.Get(reasonField), s.clock.Now())
	switch {
	case err == nil:
		s.logger.Warn("strategy resumed", "strategy", name, "change_source", "phone")
		backToStrategies(w, r, "resumed")
	case errors.Is(err, books.ErrNotPaused):
		backToStrategies(w, r, "notpaused")
	case errors.Is(err, books.ErrNoReason):
		backToStrategies(w, r, "noreason")
	default:
		refuse(w, r, "the handler failed", http.StatusInternalServerError,
			"The resume could not be recorded, so the strategy is still paused. Try again.")
	}
}
