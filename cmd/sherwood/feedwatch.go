package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/alexherrero/sherwood/internal/clock"
	"github.com/alexherrero/sherwood/internal/feed"
	"github.com/alexherrero/sherwood/internal/notify"
	"github.com/alexherrero/sherwood/internal/scheduler"
	"github.com/alexherrero/sherwood/internal/store"
)

// The research-feed job notices when AI Ideas stop arriving. The research
// job runs on the Mac, so the NAS sees only that no new feed has come. Every
// day at 14:00 ET it reads when the latest one arrived. Once that is past
// feed.StaleAfter, when AI Ideas says it is out of date, the run fails and
// sends notify.IdeasStopped.
//
// It alerts once for each time the feed stops: the days after are skipped
// until a new feed arrives. Before the first feed there is nothing to stop,
// so it is skipped then too. It only reads, and nothing about trading
// depends on it.

// feedWatchJob is the job's name. Never rename it once it has run.
const feedWatchJob = "research-feed"

// feedWatchHour is 14:00 ET. A feed uploaded before 02:00 ET, by a Mac on
// the west coast, is past StaleAfter by then on the day after it was made, so
// one missed night is noticed that same day. It is also late enough for a Mac
// that slept through the night to have woken and caught up.
const feedWatchHour = 14

func registerFeedWatch(sched *scheduler.Scheduler, clk clock.Clock, db *store.Store, logger *slog.Logger) error {
	return sched.Register(scheduler.Job{
		Name:     feedWatchJob,
		Hour:     feedWatchHour,
		EveryDay: true,
		Alert:    notify.IdeasStopped(),
		Run: func(ctx context.Context, r scheduler.Run) error {
			err := checkFeed(ctx, clk, db.Reader())
			if err == nil {
				logger.Info("the research feed is up to date", "job", r.Job, "trading_date", r.Date())
			}
			return err
		},
	})
}

// checkFeed fails when the latest feed is out of date and no run has failed
// for it yet.
func checkFeed(ctx context.Context, clk clock.Clock, q *sql.DB) error {
	up, err := feed.LatestUpload(ctx, q)
	if err != nil {
		return err
	}
	if up == nil {
		return scheduler.Skip("no research feed has arrived yet")
	}
	if feed.Fresh(up.At, clk.Now()) {
		return nil
	}
	arrived := up.At.In(clock.Eastern).Format("2 Jan 2006, 15:04 ET")
	// This run's own row says running, so only an earlier date is found.
	var told string
	err = q.QueryRowContext(ctx,
		`SELECT trading_date FROM job_runs
		 WHERE job_name = ? AND outcome = 'failed' AND started_at > ?
		 ORDER BY trading_date LIMIT 1`, feedWatchJob, store.FormatTime(up.At)).Scan(&told)
	switch {
	case err == nil:
		return scheduler.Skip(fmt.Sprintf("still no new AI Ideas since %s; the alert was on %s", arrived, told))
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("reading the earlier checks: %w", err)
	}
	return fmt.Errorf("no new AI Ideas since %s; the research job's log on the Mac says why", arrived)
}
