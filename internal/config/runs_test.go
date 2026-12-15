package config

import (
	"slices"
	"testing"

	"github.com/alexherrero/sherwood/internal/clock"
)

// withRuns gives strategy beta the lines in runs, written under its limits.
func withRuns(t *testing.T, runs string) string {
	t.Helper()
	return replaced(t, validStrategy, "      max_loss_from_peak: 0.10\n", "      max_loss_from_peak: 0.10\n"+runs)
}

func TestAStrategyWithoutRunsKeepsTheDefaultSchedule(t *testing.T) {
	s, err := ParseStrategy([]byte(validStrategy))
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range s.Strategies {
		if def.Scheduled() || def.Runs != nil || def.Days != "" {
			t.Errorf("%s: runs %v, days %q; want none", def.Name, def.Runs, def.Days)
		}
	}
}

func TestRunsAreReadInEasternTime(t *testing.T) {
	s, err := ParseStrategy([]byte(withRuns(t, "    runs: [\"09:30\", \"16:00\", \"21:30\"]\n")))
	if err != nil {
		t.Fatal(err)
	}
	beta := s.Strategies[1]
	want := []clock.TimeOfDay{clock.At(9, 30), clock.At(16, 0), clock.At(21, 30)}
	if !beta.Scheduled() || !slices.Equal(beta.Runs, want) || beta.Days != DaysTradingDays {
		t.Errorf("runs %v, days %q; want %v on trading days", beta.Runs, beta.Days, want)
	}
	if s.Strategies[0].Scheduled() {
		t.Error("alpha has runs it never set")
	}
	if beta.Market() != clock.Stocks {
		t.Errorf("market %q", beta.Market())
	}
}

func TestTradingDaysMayBeNamed(t *testing.T) {
	s, err := ParseStrategy([]byte(withRuns(t, "    runs: [\"16:00\"]\n    days: trading_days\n")))
	if err != nil {
		t.Fatal(err)
	}
	if d := s.Strategies[1].Days; d != DaysTradingDays {
		t.Errorf("days %q", d)
	}
}

// every_day is for a market open every day (task 012's crypto); the stock
// market is shut at weekends, so a stock strategy is refused it.
func TestEveryDayIsRefusedForTheStockMarket(t *testing.T) {
	refuse(t, withRuns(t, "    runs: [\"10:00\"]\n    days: every_day\n"),
		`strategy "beta": days is every_day, but the stocks market is closed on weekends`, "use trading_days")
}

func TestARunWhenTheMarketIsClosedIsRefusedByName(t *testing.T) {
	refuse(t, withRuns(t, "    runs: [\"09:30\", \"20:30\"]\n"),
		`strategy "beta": runs has 20:30 ET, when the market is closed`, "pauses every day from 20:00 to 21:00 ET")
}

func TestBadRunsAreRefused(t *testing.T) {
	cases := map[string]string{
		"    runs: []\n":                              "runs is empty",
		"    runs: [\"9:30\"]\n":                      `runs[0] is "9:30", which is not a time of day`,
		"    runs: [\"24:00\"]\n":                     `runs[0] is "24:00"`,
		"    runs: [\"16:00\", \"16:00\"]\n":          "runs lists 16:00 more than once",
		"    runs: [\"16:00\"]\n    days: weekdays\n": `days is "weekdays"; give trading_days or every_day`,
		"    days: trading_days\n":                    "the strategy sets no runs",
		"    runs: [\"04:00\", \"06:00\", \"09:30\", \"12:00\", \"16:00\", \"19:00\", \"22:00\"]\n": "runs lists 7 times, but a strategy runs at most 6",
	}
	for runs, want := range cases {
		refuse(t, withRuns(t, runs), want)
	}
}

func TestSixRunsAreAllowed(t *testing.T) {
	s, err := ParseStrategy([]byte(withRuns(t, "    runs: [\"00:30\", \"04:00\", \"09:30\", \"12:00\", \"16:00\", \"21:00\"]\n")))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.Strategies[1].Runs); n != MaxRuns {
		t.Errorf("%d runs", n)
	}
}
