package web

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// routeFlow is one or more kinds of jobs that have the same places in the same order.
type routeFlow struct {
	Kinds string
	Only  string // which of them are not for all repositories
	Steps []routeStep
}

// routeStep is a position in the order. Its places share the jobs.
type routeStep struct {
	Places []routePlace
	Now    bool   // the next jobs go there
	Closed bool   // none of its places gets a job, and that is not only because the controller has just started
	Text   string // when it gets jobs
}

// routePlace is a place in a step, as it is now.
type routePlace struct {
	status.RoutePlace
	CountsAs    float64 // with the label of this kind of job
	Paid        bool    // these jobs go there also when the limits are reached
	Text        string  // the most important number, or why it gets no job
	All         string  // its use of all its limits
	Counting    bool    // the controller has just started and does not know the use yet
	Value, Most float64 // the use as a part of the limit, if Most is not 0
	Trouble     string  // of the fleet: why jobs that go there may wait long
}

// Routes has the way of each kind of job.
func (o overview) Routes() (flows []routeFlow) {
	for _, k := range o.Route.Kinds {
		i := slices.IndexFunc(o.Route.Kinds, func(other status.RouteKind) bool {
			return slices.EqualFunc(k.Ways, other.Ways, func(a, b status.RouteWay) bool {
				return a.Name == b.Name && a.Fleet == b.Fleet && a.Step == b.Step && a.CountsAs == b.CountsAs && a.Paid == b.Paid
			})
		})
		if first := o.Route.Kinds[i].Name; first != k.Name { // the same places in the same order are one flow
			for j := range flows {
				if name, _, _ := strings.Cut(flows[j].Kinds, ", "); name == first {
					flows[j].Kinds += ", " + k.Name
					flows[j].Only += onlyFor(k)
				}
			}
			continue
		}
		flow := routeFlow{Kinds: k.Name, Only: onlyFor(k)}
		for n, w := range k.Ways {
			for _, p := range o.Route.Places {
				if p.Name != w.Name || p.Fleet != w.Fleet {
					continue
				}
				if n == 0 || w.Step != k.Ways[n-1].Step {
					flow.Steps = append(flow.Steps, routeStep{Now: w.Step == k.Ways[k.Now].Step})
				}
				last := &flow.Steps[len(flow.Steps)-1]
				p.Full = w.Full
				one := o.routePlace(p)
				if w.Paid || w.Past != "" {
					one = o.placePast(p, w.Paid, w.Past)
				}
				one.CountsAs = w.CountsAs
				last.Places = append(last.Places, one)
			}
		}
		before := true // the step that gets the jobs
		for i := range flow.Steps {
			s := &flow.Steps[i]
			has := func(of func(routePlace) bool) bool { return slices.ContainsFunc(s.Places, of) }
			switch {
			case s.Now:
				s.Text, before = "Jobs go here now", false
			case !before && len(flow.Steps[i-1].Places) > 1:
				s.Text = "When those are full"
			case !before:
				s.Text = "When it is full"
			case !has(func(p routePlace) bool { return !p.Counting }):
				s.Text = "Just started"
			case has(func(p routePlace) bool { return p.Full == status.FullUnknown }):
				s.Text, s.Closed = "Skipped", true
			default:
				s.Text, s.Closed = "Full", true
			}
		}
		flows = append(flows, flow)
	}
	return flows
}

// onlyFor says whose workflows may ask with a kind, if not all.
func onlyFor(k status.RouteKind) string {
	if len(k.Repositories) == 0 {
		return ""
	}
	return ". " + k.Name + " is only for " + strings.Join(k.Repositories, ", ")
}

func (o overview) routePlace(p status.RoutePlace) routePlace {
	one := routePlace{RoutePlace: p}
	var minutes, jobs string
	if p.MaxMinutes > 0 {
		minutes = thousands(int(p.Minutes)) + " of " + thousands(int(p.MaxMinutes)) + " min"
		one.All = minutes + " used"
		if p.Minutes > p.MaxMinutes { // "2,578 of 1" says nothing
			minutes = thousands(int(p.Minutes)) + " min"
			one.All = minutes + " used, the limit is " + thousands(int(p.MaxMinutes))
		}
	}
	if p.MaxJobs > 0 {
		jobs = thousands(p.Jobs) + " of " + thousands(p.MaxJobs) + " jobs"
		if one.All != "" {
			one.All += ", "
		}
		one.All += jobs
	}
	switch {
	case p.Full == status.FullMinutes:
		t := o.Now.UTC()
		one.Text = "full until " + time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("2 Jan")
	case p.Full == status.FullUnknown:
		one.Text, one.All, one.Counting = "use not known", "", o.Route.Starting
		if one.Counting {
			one.Text = "counting"
		}
	case p.Full == status.FullJobs:
		one.Text = jobs
	case !p.Limited:
		one.Text = "no limit"
		if p.Fleet {
			one.Text = o.jobsOf(p.Name) + ", no limit"
		}
	case minutes == "" || jobs != "" && float64(p.Jobs)/float64(p.MaxJobs) > p.Minutes/p.MaxMinutes: // of two limits the one that is used more
		one.Text, one.Value, one.Most = jobs, float64(p.Jobs), float64(p.MaxJobs)
	default:
		one.Text, one.Value, one.Most = minutes, p.Minutes, p.MaxMinutes
	}
	if p.Fleet && o.HoursUsed() {
		one.Trouble = "no new VMs"
	}
	return one
}

// placePast is a place that gets jobs also when its limits are reached. The minutes of the provider may last longer than our limit, so nobody
// knows here whether a job is paid.
func (o overview) placePast(p status.RoutePlace, paid bool, past status.Full) routePlace {
	p.Full = past
	one := o.routePlace(p)
	one.Paid, one.Full = paid, ""
	switch {
	case one.Counting:
	case past == status.FullUnknown:
		one.Text += ", may be paid"
	case past == status.FullMinutes:
		one.Text = thousands(int(p.Minutes)) + " min, may be paid"
	case past == status.FullJobs:
		one.Text += ", more may wait"
	default:
		one.Text += ", then paid"
	}
	return one
}

// jobsOf says how many jobs of a profile wait or run.
func (o overview) jobsOf(profile string) string {
	n := 0
	for _, q := range o.Queues {
		if q.Profile == profile {
			n += q.AllWaiting() + q.Running
		}
	}
	if n == 1 {
		return "1 job"
	}
	return thousands(n) + " jobs"
}

// thousands writes 1600 as 1,600.
func thousands(n int) string {
	text := strconv.Itoa(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}
