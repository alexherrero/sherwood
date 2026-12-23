package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/holdings"
	"github.com/alexherrero/sherwood/internal/notify"
	"github.com/alexherrero/sherwood/internal/proposal"
)

// Propose now turns the latest recorded signals into orders for the next
// session when you ask, as the after-close run does on time. It never runs
// the rules again: it proposes from the signals already recorded. A run you
// asked for is not a catch-up, so it proposes buys; a session that has
// already opened still refuses them, and every order still passes the risk
// check and waits for your approval.
const proposePath = "/approvals/propose"

// proposeNow is the Approvals card for Propose now.
type proposeNow struct {
	// SignalDate is the latest trading date with recorded signals, and
	// Session the trading date its orders would be for.
	SignalDate, Session string
}

// lastNotice holds actions' outcomes until the page each one redirects to
// shows it, once. Each outcome has its own random id, carried in the
// redirect, so one action's outcome never shows on another's page.
type lastNotice struct {
	mu    sync.Mutex
	byID  map[string]notice
	order []string
}

// maxNotices is how many outcomes are kept waiting to be shown.
const maxNotices = 32

// set keeps n and returns its id, dropping the oldest outcome when full.
func (p *lastNotice) set(n notice) string {
	id, err := handTokenOf()
	if err != nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.byID == nil {
		p.byID = map[string]notice{}
	}
	p.byID[id] = n
	p.order = append(p.order, id)
	if len(p.order) > maxNotices {
		delete(p.byID, p.order[0])
		p.order = p.order[1:]
	}
	return id
}

// take returns the outcome with id and forgets it, or nil.
func (p *lastNotice) take(id string) *notice {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, ok := p.byID[id]
	if !ok {
		return nil
	}
	delete(p.byID, id)
	return &n
}

// noticeParam carries an outcome's id in a redirect.
const noticeParam = "n"

// newProposer builds the proposer Propose now runs. Nothing is notified:
// you are on the phone that asked.
func (s *Server) newProposer() (*proposal.Proposer, error) {
	return proposal.New(proposal.Config{Store: s.store, Clock: s.clock, Calendar: s.calendar, Strategy: s.strategy,
		Checker: s.checker, Switch: s.stop, Notifier: notify.Nowhere, BrokerHealthy: s.brokerHealthy, Mode: s.mode, Logger: s.logger})
}

// latestSignalDate is the latest trading date, up to today, with signals
// recorded for a strategy that trades at the 09:35 send. ok is false when
// there is none.
func (s *Server) latestSignalDate(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, now time.Time) (time.Time, bool, error) {
	var names []string
	var args []any
	for _, def := range s.strategy.Strategies {
		if !def.Scheduled() {
			names = append(names, "?")
			args = append(args, def.Name)
		}
	}
	if len(names) == 0 {
		return time.Time{}, false, nil
	}
	args = append(args, clock.DateOf(now).Format(clock.DateLayout))
	var d sql.NullString
	err := q.QueryRowContext(ctx, `SELECT max(trading_date) FROM signals WHERE strategy IN (`+
		strings.Join(names, ", ")+`) AND trading_date <= ?`, args...).Scan(&d)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("web: the latest signals: %w", err)
	}
	if !d.Valid {
		return time.Time{}, false, nil
	}
	t, err := time.ParseInLocation(clock.DateLayout, d.String, clock.Eastern)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("web: the latest signals' date %q: %w", d.String, err)
	}
	return t, true, nil
}

// proposeCard is the Propose now card's dates, or nil when no signals are
// recorded.
func (s *Server) proposeCard(ctx context.Context, tx *sql.Tx, now time.Time) (*proposeNow, error) {
	date, ok, err := s.latestSignalDate(ctx, tx, now)
	if err != nil || !ok {
		return nil, err
	}
	session, err := s.calendar.NextTradingDay(date)
	if err != nil {
		return nil, fmt.Errorf("web: %w", err)
	}
	return &proposeNow{SignalDate: date.Format("Mon 2 Jan"), Session: session.Format("Mon 2 Jan")}, nil
}

// propose runs Propose now and goes back to Approvals with its outcome.
func (s *Server) propose(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	n, err := s.proposeOnce(ctx)
	if err != nil {
		s.logger.Error("propose now failed", "reason", err.Error())
		n = notice{Class: "notice--warning", Title: "Nothing was proposed.",
			Body: "Sherwood could not make the orders: " + err.Error()}
	}
	id := s.proposals.set(n)
	http.Redirect(w, r, approvalsPath+"?result=proposed&"+noticeParam+"="+id, http.StatusSeeOther)
}

// proposeOnce proposes from the latest recorded signals and words the
// outcome.
func (s *Server) proposeOnce(ctx context.Context) (notice, error) {
	now := s.clock.Now()
	date, ok, err := s.latestSignalDate(ctx, s.store.Reader(), now)
	if err != nil {
		return notice{}, err
	}
	if !ok {
		return notice{Class: "notice--info", Title: "Nothing to propose.",
			Body: "No signals have been recorded yet. The rules record them at each after-close run."}, nil
	}
	day := proposal.Day{Date: date}
	set, err := holdings.Current(ctx, s.store.Reader())
	switch {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return notice{}, err
	default:
		day.Holdings = set
	}
	switch c, err := holdings.LatestCash(ctx, s.store.Reader()); {
	case errors.Is(err, holdings.ErrNone):
	case err != nil:
		return notice{}, err
	default:
		day.Cash = &c
	}
	prop, err := s.newProposer()
	if err != nil {
		return notice{}, err
	}
	res, err := prop.Propose(ctx, day)
	if err != nil {
		return notice{}, err
	}
	return proposeNotice(date, res), nil
}

// proposeNotice words what a Propose now did.
func proposeNotice(date time.Time, res proposal.Result) notice {
	from := "the signals recorded for " + date.Format("Mon 2 Jan")
	session := "the session of " + res.Session.Format("Mon 2 Jan")
	var parts []string
	if res.Waiting > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting for your approval", res.Waiting))
	}
	if res.Protective > 0 {
		parts = append(parts, fmt.Sprintf("%d protective sells approved", res.Protective))
	}
	if res.Blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked by the risk check", res.Blocked))
	}
	if res.Existing > 0 {
		parts = append(parts, fmt.Sprintf("%d already proposed earlier", res.Existing))
	}
	made := res.Waiting + res.Protective + res.Blocked
	n := notice{Class: "notice--info"}
	switch {
	case made > 0:
		n.Title = fmt.Sprintf("Proposed %d orders for %s.", made, session)
	case res.Existing > 0:
		n.Title = "Those orders were already proposed."
	default:
		n.Title, n.Class = "No orders were made.", "notice--warning"
	}
	body := "From " + from + ": "
	if len(parts) == 0 {
		body += "no orders."
	} else {
		body += strings.Join(parts, ", ") + "."
	}
	if len(res.Skipped) > 0 {
		body += fmt.Sprintf(" %d signals made no order: %s.", len(res.Skipped), strings.Join(res.Skipped, "; "))
	}
	if res.Waiting > 0 {
		body += " Approve them below before 9:35 am ET on " + res.Session.Format("Mon 2 Jan") + "."
	}
	n.Body = body
	return n
}
