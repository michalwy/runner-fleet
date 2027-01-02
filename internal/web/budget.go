package web

import (
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	// paceAfter is how much of a month must have passed before its pace says anything.
	paceAfter = 3 * 24 * time.Hour
	// tooFew minutes are not enough for one more job.
	tooFew = 10
)

// budget is what is left of the free minutes of this month.
type budget struct {
	Month, Next string // Next is the day of the new ones
	Places      []budgetPlace
}

// budgetPlace is a place with a limit of minutes.
type budgetPlace struct {
	status.RoutePlace
	Part     string // of the limit that is used, in percent
	Left     string
	Used     string
	Pace     string // how long they last
	Out      bool   // none are left for a job
	Counting bool   // the controller has just started and does not know it yet
}

// Budget has each place with a limit of minutes once, or is nil if there is none.
func (o overview) Budget() *budget {
	now := o.Now.UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	next := month.AddDate(0, 1, 0)
	b := &budget{Month: month.Format("January"), Next: next.Format("2 Jan")}
	for _, p := range o.Route.Places {
		if p.MaxMinutes <= 0 {
			continue
		}
		one := budgetPlace{RoutePlace: p}
		limit := thousands(int(p.MaxMinutes))
		if p.Unknown != "" {
			one.Part, one.Left, one.Used, one.Pace, one.Counting = "–", "–", "limit "+limit, "use not known", o.Route.Starting
			if one.Counting {
				one.Pace = "counting"
			}
			b.Places = append(b.Places, one)
			continue
		}
		// Rounded down: 100% only when the whole limit is used.
		one.Part = thousands(int(100*p.Minutes/p.MaxMinutes)) + "%"
		left := max(0, p.MaxMinutes-p.Minutes)
		one.Left, one.Out = thousands(int(left)), left < tooFew
		one.Used = thousands(int(p.Minutes)) + " of " + limit + " used"
		if p.Minutes > p.MaxMinutes {
			one.Used = thousands(int(p.Minutes)) + " used, limit " + limit
		}
		one.Pace = lasts(p, month, next, now, one.Out)
		if kinds := o.paidAt(p.Name); one.Out && kinds != "" {
			one.Pace += ", may be paid for " + kinds
		}
		b.Places = append(b.Places, one)
	}
	if len(b.Places) == 0 {
		return nil
	}
	return b
}

// paidAt names the kinds of jobs that still go to a place when its minutes are used up.
func (o overview) paidAt(place string) string {
	var kinds []string
	for _, k := range o.Route.Kinds {
		if slices.ContainsFunc(k.Ways, func(w status.RouteWay) bool { return w.Paid && !w.Fleet && w.Name == place }) {
			kinds = append(kinds, k.Name)
		}
	}
	return strings.Join(kinds, ", ")
}

// lasts says how long the minutes last if the rest of the month is like the part that has passed.
func lasts(p status.RoutePlace, month, next, now time.Time, out bool) string {
	passed := now.Sub(month)
	switch {
	case out:
		return "used up"
	case passed < paceAfter:
		return "pace not known yet"
	case p.Minutes <= 0:
		return "lasts the month"
	}
	end := month.Add(time.Duration(float64(passed) * p.MaxMinutes / p.Minutes))
	if !end.Before(next) {
		return "lasts the month"
	}
	return "used up about " + end.Format("2 Jan")
}
