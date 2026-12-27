package web

import (
	"fmt"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
)

const (
	forecastFrom  = 28 * oneDay    // how far back it looks: four weeks, so each day of the week counts the same
	forecastLeast = 12 * time.Hour // with less history there is none
	forecastWeek  = 7 * oneDay     // with less it is rough, because it knows no whole week
)

// habit is what the fleet usually costs in an hour, as the history says it.
type habit struct {
	usd   [2][24]float64 // in all of these hours, on working days and at weekends, for each hour of the day in UTC
	hours [2][24]int     // how many of them there were
	known time.Duration
}

// habitOf counts the whole hours after the first VM. Those that cost nothing are not in the list, but they count.
func habitOf(spent []history.Hour, first, now time.Time) (h habit) {
	cost := make(map[time.Time]float64, len(spent))
	for _, s := range spent {
		cost[s.At.UTC()] = s.Cost
	}
	from := now.Truncate(time.Hour).Add(-forecastFrom)
	if first.IsZero() {
		return h
	} else if first.After(from) {
		from = first
	}
	for t := from.UTC().Add(time.Hour - 1).Truncate(time.Hour); !t.Add(time.Hour).After(now); t = t.Add(time.Hour) {
		h.usd[weekend(t)][t.Hour()] += cost[t]
		h.hours[weekend(t)][t.Hour()]++
		h.known += time.Hour
	}
	return h
}

func weekend(t time.Time) int {
	if d := t.Weekday(); d == time.Saturday || d == time.Sunday {
		return 1
	}
	return 0
}

// at is what an hour costs: like the same hour of other days, working days and weekends apart after a week. In the first day it is the average of all.
func (h habit) at(t time.Time) float64 {
	usd, hours := 0.0, 0
	for kind := range h.usd {
		for hour := range h.usd[kind] {
			if h.known < oneDay || hour == t.Hour() && (h.known < forecastWeek || kind == weekend(t)) {
				usd, hours = usd+h.usd[kind][hour], hours+h.hours[kind][hour]
			}
		}
	}
	return usd / float64(max(1, hours))
}

// between is what the time costs that is left.
func (h habit) between(from, to time.Time) (usd float64) {
	for t := from.UTC(); t.Before(to); {
		next := t.Truncate(time.Hour).Add(time.Hour)
		usd += h.at(t) * next.Sub(t).Hours()
		t = next
	}
	return usd
}

// forecast is what something will have cost at its end. Without a text there is none.
type forecast struct {
	Text, Why string
	Rough     bool
}

func (h habit) forecast(name, end string, spent float64, now, to time.Time) forecast {
	total := spent + h.between(now, to)
	switch {
	case h.known < forecastLeast:
		return forecast{Why: "It needs 12 hours of history in the database."}
	case total <= 0:
		return forecast{Why: "Nothing with a known price is in the history."}
	}
	usual := "what it usually costs at that time of the day"
	switch {
	case h.known < oneDay:
		usual = "the average"
	case h.known >= forecastWeek:
		usual += ", working days and weekends apart"
	}
	why := fmt.Sprintf("Expected until the end of %s in UTC: what it has cost so far (%s), and for each hour that is left %s, from the last %s.", end, money(spent), usual, lasting(h.known))
	if h.known < forecastWeek {
		why += " It is rough, because the history is shorter than a week."
	}
	return forecast{Text: name + " ~" + rounded(total), Why: why, Rough: h.known < forecastWeek}
}

func lasting(d time.Duration) string {
	if d < 2*oneDay {
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// rounded writes USD without a precision that a forecast does not have.
func rounded(usd float64) string {
	switch {
	case usd >= 9.95:
		return fmt.Sprintf("$%.0f", usd)
	case usd >= 0.995:
		return fmt.Sprintf("$%.1f", usd)
	}
	return money(usd)
}

// Forecasts are for the end of today and of this month. An old answer of the database is good for as long as its day or month lasts.
func (o overview) Forecasts() (all struct{ Day, Month forecast }) {
	u, now := o.Uses, o.Now.UTC()
	if u.at.IsZero() {
		if u.failed {
			all.Day.Why = "The database does not answer."
		}
		all.Month = all.Day
		return all
	}
	h, at := habitOf(u.spent, u.first, u.at), u.at.UTC()
	today, begins := now.Truncate(oneDay), month(now, 0)
	all.Day.Why, all.Month.Why = "The database does not answer.", "The database does not answer."
	if !at.Before(today) {
		spent := 0.0
		for _, s := range u.spent {
			if !s.At.Before(today) {
				spent += s.Cost
			}
		}
		all.Day = h.forecast("Today", "today", spent, at, today.Add(oneDay))
	}
	if !at.Before(begins) {
		all.Month = h.forecast(begins.Format("Jan"), begins.Format("January"), u.month.Cost, at, month(now, -1))
	}
	return all
}
