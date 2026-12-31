package elsewhere

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/status"
)

// include finds out which jobs ran on the free minutes of their places: in the order in which they ended, until the minutes are used up. The job that
// passes the limit is the first one that is paid. Those that still run come last. What nobody can know stays as it was.
func (w *Watcher) include(now time.Time, current []status.Current) {
	for _, p := range w.Config.Places {
		if p.FreeMinutes > 0 {
			w.includeAt(p, now, current)
		}
	}
}

func (w *Watcher) includeAt(p config.Place, now time.Time, current []status.Current) {
	type one struct {
		of     *repo
		id     int64
		job    status.Job
		weight float64
	}
	var ended []one
	for _, r := range w.repos {
		for id, j := range r.ended {
			if j.Place == p.Name {
				ended = append(ended, one{r, id, j, Counts(w.Config.Places, j.Place, j.Machine, j.Free)})
			}
		}
	}
	slices.SortFunc(ended, func(a, b one) int { return cmp.Or(a.job.Ended.Compare(b.job.Ended), cmp.Compare(a.id, b.id)) })
	always := math.IsInf(float64(p.FreeMinutes), 1)
	fits := func(used, weight float64) bool { return always || weight > 0 && used <= float64(p.FreeMinutes) }

	// used is how much the place has had in a month up to a job. The history has the sum up to a time, which can be later than that job.
	used := map[time.Time]float64{}
	known := map[time.Time]bool{}
	for _, month := range []time.Time{MonthOf(now), MonthOf(MonthOf(now).Add(-time.Hour))} {
		if always {
			known[month] = true
			continue
		}
		if w.month == nil {
			continue
		}
		minutes, to, ok := w.month.Before(month, now, p.Name)
		used[month], known[month] = minutes, ok
		for _, e := range ended {
			if ok && e.job.Ended.Before(to) && MonthOf(e.job.Ended).Equal(month) {
				used[month] -= began(e.job.Ran) * e.weight
			}
		}
	}
	for _, e := range ended {
		month := MonthOf(e.job.Ended)
		if !known[month] {
			continue
		}
		used[month] += began(e.job.Ran) * e.weight
		if !e.job.Free && !e.job.Unsure {
			e.job.Included = fits(used[month], e.weight)
			e.of.ended[e.id] = e.job
		}
	}
	month := MonthOf(now)
	if !known[month] {
		return
	}
	for i := len(current) - 1; i >= 0; i-- { // the oldest first
		j := &current[i]
		if j.Place != p.Name || j.Started.IsZero() {
			continue
		}
		weight := Counts(w.Config.Places, j.Place, j.Machine, j.Free)
		used[month] += began(now.Sub(j.Started)) * weight
		if !j.Free && fits(used[month], weight) {
			j.Included, j.Cost, j.Saved = true, 0, j.Cost
		}
	}
}
