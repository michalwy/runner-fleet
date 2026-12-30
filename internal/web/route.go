package web

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// routeRow is one or more kinds of jobs that have the same places.
type routeRow struct {
	Kinds string
	Steps [][]routePlace // in order; the places of a step share the jobs
}

// routePlace is a place in such a row, as it is now.
type routePlace struct {
	status.RoutePlace
	CountsAs float64 // with the label of this kind of job
	Now      bool    // the next jobs go there
	State    string  // in a few words
	Text     string  // its limits
	Trouble  string  // of the fleet: why jobs that go there may wait long
}

// Class is the colour of the state.
func (p routePlace) Class() string {
	switch {
	case p.Full != "":
		return "closed"
	case p.Now:
		return "now"
	}
	return ""
}

// Routes has the places of each kind of job in order.
func (o overview) Routes() (rows []routeRow) {
	for _, k := range o.Route.Kinds {
		i := slices.IndexFunc(o.Route.Kinds, func(other status.RouteKind) bool {
			return slices.EqualFunc(k.Ways, other.Ways, func(a, b status.RouteWay) bool {
				return a.Name == b.Name && a.Fleet == b.Fleet && a.Step == b.Step && a.CountsAs == b.CountsAs
			})
		})
		if first := o.Route.Kinds[i].Name; first != k.Name { // the same places in the same order are one row
			for j := range rows {
				if name, _, _ := strings.Cut(rows[j].Kinds, ", "); name == first {
					rows[j].Kinds += ", " + k.Name
				}
			}
			continue
		}
		row := routeRow{Kinds: k.Name}
		for n, w := range k.Ways {
			for _, p := range o.Route.Places {
				if p.Name != w.Name || p.Fleet != w.Fleet {
					continue
				}
				if n == 0 || w.Step != k.Ways[n-1].Step {
					row.Steps = append(row.Steps, nil)
				}
				last := &row.Steps[len(row.Steps)-1]
				p.Full = w.Full
				one := o.routePlace(p, p.Full == "" && w.Step == k.Ways[k.Now].Step)
				one.CountsAs = w.CountsAs
				*last = append(*last, one)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func (o overview) routePlace(p status.RoutePlace, now bool) routePlace {
	one := routePlace{RoutePlace: p, Now: now, State: "has room"}
	if now {
		one.State = "jobs go here now"
	}
	var limits []string
	if p.MaxMinutes > 0 {
		unit := " min"
		if p.Weighted {
			unit = " counted min"
		}
		if p.Minutes > p.MaxMinutes { // "2,578 of 1" says nothing
			limits = append(limits, thousands(int(p.Minutes))+unit+" used, the limit is "+thousands(int(p.MaxMinutes)))
		} else {
			limits = append(limits, thousands(int(p.Minutes))+" of "+thousands(int(p.MaxMinutes))+unit+" used")
		}
	}
	if p.MaxJobs > 0 {
		limits = append(limits, thousands(p.Jobs)+" of "+thousands(p.MaxJobs)+" jobs")
	}
	switch p.Full {
	case status.FullMinutes:
		t := o.Now.UTC()
		one.State = "no minutes until " + time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("2 Jan")
	case status.FullJobs:
		one.State = "full"
	case status.FullUnknown:
		one.State, limits = "use not known", []string{"no job until it is"}
	}
	one.Text = strings.Join(limits, ", ")
	if !p.Limited {
		one.Text = "no limit"
	}
	if p.Fleet && o.HoursUsed() {
		one.Trouble = "no new VMs"
	}
	return one
}

// thousands writes 1600 as 1,600.
func thousands(n int) string {
	text := strconv.Itoa(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}
