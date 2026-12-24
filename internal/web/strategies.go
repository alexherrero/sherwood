package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/alexherrero/sherwood/internal/books"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/limits"
	"github.com/alexherrero/sherwood/internal/money"
)

// Each strategy's page shows its own limits in force and whether it is
// paused, and Strategies lists them all (strategiespage.go). A strategy pauses when its book falls
// its max_loss_from_peak below its highest value; only you resume it, from
// its page, on an approval device, with a reason. Its limits are tightened
// there too.
const (
	resumePath = "/settings/strategies/resume"
	// tightenStrategyPath tightens one of a strategy's limits, with the
	// fields strategyField, limitField and valueField.
	tightenStrategyPath = "/settings/strategies/limits"
	// The resume form's fields: which strategy, and why (reasonField, as
	// for the stop switch's reset).
	strategyField = "strategy"
)

// strategyResults are the words the page shows after a strategy action,
// picked by the ?strategy= value.
var strategyResults = map[string]pushResult{
	"resumed": {Class: "notice--info", Title: "The strategy is resumed.",
		Body: "Its buys are checked as usual from now on, and its peak starts again from the next close. The resume is recorded with your reason."},
	"notpaused": {Class: "notice--info", Title: "Nothing was changed.", Body: "That strategy is not paused."},
	"noreason": {Class: "notice--warning", Title: "The strategy was not resumed.",
		Body: "A resume needs a reason, of at most 500 characters."},
	"tightened": {Class: "notice--info", Title: "The strategy's limit is stricter now.",
		Body: "It applies at once to the strategy's orders checked from now on, and the change is recorded with this device's tap. It lasts until the strategy file changes."},
	"looser": {Class: "notice--warning", Title: "The strategy's limit was not changed.",
		Body: "That would loosen it. A loosening is made by editing the strategy's limits in the strategy file on the NAS and restarting, never from the app."},
	"same": {Class: "notice--info", Title: "The strategy's limit was not changed.", Body: "That is already the limit in force."},
	"invalid": {Class: "notice--warning", Title: "The strategy's limit was not changed.",
		Body: "That is not a valid value for this limit. Write a share like 0.10 for 10%, an amount like 500.00, or a whole number."},
	"unknown": {Class: "notice--warning", Title: "The strategy's limit was not changed.", Body: "That strategy or limit cannot be changed from the app."},
}

// strategyView is one strategy's limits and pause.
type strategyView struct {
	Name string
	// Href is the strategy's page.
	Href string
	// Capital is the strategy's capital in the strategy file; Given is the
	// capital it has been given, when that differs. Waiting says why a
	// strategy never given its capital is still waiting, or is "".
	Capital, Given, Waiting string
	// Limits are the strategy's limits in force.
	Limits []strategyLimitView
	// Paused is the pause's reason, or "" when the strategy is not paused;
	// PausedAt says when.
	Paused   string
	PausedAt string
}

// strategyLimitView is one of a strategy's limits.
type strategyLimitView struct {
	Key   string
	Words string
	// Value is the value in force in words; Current is it as written, for
	// the form.
	Value   string
	Current string
	// Inherited is true when the strategy takes the limit from the file's
	// top-level limits.
	Inherited bool
	// Tightened says when the value was tightened from the phone app, or is
	// "".
	Tightened string
}

// loadStrategies reads each strategy's limits in force and the pauses.
func (s *Server) loadStrategies(ctx context.Context, tx *sql.Tx) ([]strategyView, error) {
	paused, err := books.Paused(ctx, tx)
	if err != nil {
		return nil, err
	}
	applied, err := limits.ReadStrategies(ctx, tx, s.strategy)
	if err != nil {
		return nil, err
	}
	given, err := books.ReadGiven(ctx, tx, s.strategy)
	if err != nil {
		return nil, err
	}
	var spare money.Money
	switch b, err := holdings.CurrentBooks(ctx, tx); {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return nil, err
	default:
		spare = b.CashOf(holdings.Unassigned)
	}
	out := make([]strategyView, 0, len(s.strategy.Strategies))
	for _, def := range s.strategy.Strategies {
		a := applied[def.Name]
		v := strategyView{Name: def.Name, Href: strategiesPath + "/" + url.PathEscape(def.Name), Capital: cents(def.Capital)}
		switch g := given[def.Name]; {
		case !g.Funded:
			v.Waiting = fmt.Sprintf("Unassigned cash is %s, less than the capital a waiting strategy needs, so it makes no buys. "+
				"The next evening run moves the capital once the cash is there, or run sherwood fund-books on the NAS", cents(spare))
		case !g.Amount.Equal(def.Capital):
			v.Given = cents(g.Amount)
		}
		for _, spec := range limits.StrategySpecs() {
			cur := spec.Value(a.Limits)
			lv := strategyLimitView{Key: spec.Key, Words: spec.Words, Value: limitWords(spec.Kind, cur), Current: cur,
				Inherited: spec.Key != "max_holdings" && !slices.Contains(a.Limits.Own, spec.Key)}
			if c, ok := a.Tightened[spec.Key]; ok {
				lv.Tightened = when(c.At)
			}
			v.Limits = append(v.Limits, lv)
		}
		if p, ok := paused[def.Name]; ok {
			v.Paused, v.PausedAt = p.Reason, when(p.At)
		}
		out = append(out, v)
	}
	return out, nil
}

// strategyChange words a change to one strategy's limit for the history.
func strategyChange(strategy, key, oldV, newV string) (setting, from, to string) {
	spec, _ := limits.LookupStrategy(key)
	return strategy + ": " + strings.ToLower(spec.Words[:1]) + spec.Words[1:], limitWords(spec.Kind, oldV), limitWords(spec.Kind, newV)
}

// mountStrategies registers the resume and tighten actions, limited to the
// approval devices like every other change to trading.
func (s *Server) mountStrategies() {
	s.HandleChange(resumePath, http.HandlerFunc(s.resume), ApprovalDevicesOnly)
	s.HandleChange(tightenStrategyPath, http.HandlerFunc(s.tightenStrategy), ApprovalDevicesOnly)
}

// backToStrategies goes back to the strategy's page, at its result; to the
// list of strategies for a name the strategy file lacks.
func (s *Server) backToStrategies(w http.ResponseWriter, r *http.Request, name, result string) {
	for _, def := range s.strategy.Strategies {
		if def.Name == name {
			http.Redirect(w, r, strategiesPath+"/"+url.PathEscape(name)+"?"+strategyField+"="+result+"#result", http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, strategiesPath+"?"+strategyField+"="+result, http.StatusSeeOther)
}

// resume ends a strategy's pause with your reason.
func (s *Server) resume(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostForm.Get(strategyField))
	err := books.Resume(r.Context(), s.store, name, r.PostForm.Get(reasonField), s.clock.Now())
	switch {
	case err == nil:
		s.logger.Warn("strategy resumed", "strategy", name, "change_source", "phone")
		s.backToStrategies(w, r, name, "resumed")
	case errors.Is(err, books.ErrNotPaused):
		s.backToStrategies(w, r, name, "notpaused")
	case errors.Is(err, books.ErrNoReason):
		s.backToStrategies(w, r, name, "noreason")
	default:
		refuse(w, r, "the handler failed", http.StatusInternalServerError,
			"The resume could not be recorded, so the strategy is still paused. Try again.")
	}
}

// tightenStrategy records a tightening of one of a strategy's limits, which
// applies at once.
func (s *Server) tightenStrategy(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PostForm.Get(strategyField))
	c, err := limits.TightenStrategy(r.Context(), s.store, s.strategy, s.clock.Now(), name,
		r.PostForm.Get(limitField), r.PostForm.Get(valueField))
	switch {
	case err == nil:
		s.logger.Warn("limit tightened", "setting", c.Setting, "old_value", c.Old, "new_value", c.New,
			"change_source", string(limits.Phone))
		s.backToStrategies(w, r, name, "tightened")
	case errors.Is(err, limits.ErrLooser):
		s.backToStrategies(w, r, name, "looser")
	case errors.Is(err, limits.ErrSame):
		s.backToStrategies(w, r, name, "same")
	case errors.Is(err, limits.ErrInvalid):
		s.backToStrategies(w, r, name, "invalid")
	case errors.Is(err, limits.ErrUnknown):
		s.backToStrategies(w, r, name, "unknown")
	default:
		refuse(w, r, "the handler failed", http.StatusInternalServerError,
			"The limit could not be recorded, so it is unchanged. Try again.")
	}
}
