package elsewhere

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	// The minutes of a month come from the history up to a time, and after it from the jobs of the last 24 hours, which are known without it.
	countEvery = time.Hour
	overlap    = 12 * time.Hour
	kept       = 20 * time.Hour
)

// Month knows from the history how many minutes the places have had since the month began. Its fields must not change after the start.
type Month struct {
	Places  []config.Place
	Minutes func(ctx context.Context, from, to time.Time) ([]status.Minutes, error)
	Log     *slog.Logger

	mu       sync.Mutex
	from, to time.Time
	minutes  map[string]float64 // by place
}

// MonthOf returns the beginning of a month. The free minutes of the places begin anew in UTC.
func MonthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Counts is how many minutes a place counts for one of a job. If it costs nothing by its price, it still counts. But GitHub does not count its standard
// runners in public repositories.
func Counts(places []config.Place, place, machine string, free bool) float64 {
	if free {
		if usd, known := Price(places, place, machine); !known || usd != 0 {
			return 0
		}
	}
	return CountsAs(places, place, machine)
}

// Run asks the history again and again until the context ends.
func (m *Month) Run(ctx context.Context) {
	fails := false
	for {
		now := time.Now()
		from, to := MonthOf(now), now.Add(-overlap)
		next := countEvery
		if to.After(from) {
			call, stop := context.WithTimeout(ctx, callTime)
			lines, err := m.Minutes(call, from, to)
			stop()
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				next = time.Minute
				if !fails {
					m.Log.Warn("the history does not say how many minutes this month had", "error", err)
				}
			default:
				minutes := map[string]float64{}
				for _, l := range lines {
					minutes[l.Place] += l.Minutes * Counts(m.Places, l.Place, l.Machine, l.Free)
				}
				m.mu.Lock()
				m.from, m.to, m.minutes = from, to, minutes
				m.mu.Unlock()
			}
			fails = err != nil
		}
		t := time.NewTimer(next)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return
		}
	}
}

// Before returns the minutes of a place in a month up to a time. Those of later jobs have to be added.
func (m *Month) Before(month, now time.Time, place string) (minutes float64, to time.Time, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.from.Equal(month) && now.Sub(m.to) < kept:
		return m.minutes[place], m.to, true
	case now.Sub(month) < kept:
		return 0, month, true
	}
	return 0, time.Time{}, false
}

// began is how many minutes of the clock began.
func began(ran time.Duration) float64 { return math.Ceil(ran.Minutes()) }
