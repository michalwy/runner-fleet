// Package route tells workflows where their jobs should run: in the fleet, or on runners of somebody else that have free minutes left. GitHub cannot
// change the label of a job that waits, so a workflow asks first, with a small job of its own. The controller answers that job without a machine.
package route

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/michalwy/runner-fleet/internal/status"
)

// Assumed is how many minutes a job counts at least until it has ended. Nobody knows before how long it takes, and too many jobs at once must not go
// over a limit.
const Assumed = 10

// mostJobs is for one question.
const mostJobs = 1000

// Place is a profile of the fleet, or a place elsewhere.
type Place struct {
	Name  string
	Fleet bool
}

// Way is a place for a kind of job, and the label for it.
type Way struct {
	Place
	Label string
	Step  int     // the position in the order; places with the same one share the jobs
	Count float64 // how many minutes the place counts for one of the clock with this label; it is 1 in the fleet
	Paid  bool    // it gets jobs of this kind also when its limits are reached, if no other place has room
}

// Limit is how much a place may get. 0: there is no such limit.
type Limit struct {
	Minutes float64 // in a month
	Jobs    int     // at once
}

// Use is how much a place has. Jobs that go on are in both.
type Use struct {
	Minutes float64
	Jobs    int
	Unknown string // why nobody knows it now
}

// Ask is what a workflow says about one of its jobs.
type Ask struct {
	Name, Kind string
	Count      int // 0: it is a single job; otherwise it has as many parts, which need a list of labels
}

// full says why there is no room for one more job, or nothing if there is. Count is that of its label.
func (l Limit) full(u Use, count float64) status.Full {
	switch {
	case l == Limit{}:
		return ""
	case u.Unknown != "":
		return status.FullUnknown
	case l.Minutes > 0 && count > 0 && u.Minutes+Assumed*count > l.Minutes:
		return status.FullMinutes
	case l.Jobs > 0 && u.Jobs >= l.Jobs:
		return status.FullJobs
	}
	return ""
}

// used is the part of the limit that is used. If minutes are limited they count alone: otherwise a place with a low limit of jobs would get few of them
// at the beginning of a month, when nothing else is used.
func (l Limit) used(u Use) float64 {
	switch {
	case l.Minutes > 0:
		return u.Minutes / l.Minutes
	case l.Jobs > 0:
		return float64(u.Jobs) / float64(l.Jobs)
	}
	return 0
}

// next returns which place gets the next job: the first one with room, or of those that share the jobs with it the one that has used the smallest part
// of its limit. So they are used up at about the same time.
//
// If none has room and the kind may be paid somewhere, nothing is paid while a place has minutes left and only too many jobs at once: the job
// waits there. After that it is the first one that may be paid. Otherwise it is the last place, which has no limit then.
func next(ways []Way, limits map[Place]Limit, use map[Place]Use) int {
	first := func(gets func(Way, status.Full) bool) int {
		best := -1
		for i, w := range ways {
			if best >= 0 && w.Step != ways[best].Step {
				break
			}
			limit, u := limits[w.Place], use[w.Place]
			if gets(w, limit.full(u, w.Count)) && (best < 0 || limit.used(u) < limits[ways[best].Place].used(use[ways[best].Place])) {
				best = i
			}
		}
		return best
	}
	if i := first(func(_ Way, full status.Full) bool { return full == "" }); i >= 0 {
		return i
	}
	if slices.ContainsFunc(ways, func(w Way) bool { return w.Paid }) {
		if i := first(func(w Way, full status.Full) bool { return full == status.FullJobs && limits[w.Place].Minutes > 0 }); i >= 0 {
			return i
		}
		return slices.IndexFunc(ways, func(w Way) bool { return w.Paid })
	}
	return len(ways) - 1
}

// Choose gives each job the label of the place of its kind that is next, after those before it. The last place of a kind has no limit or may be paid. It
// returns a label or a list of labels for each job, and how many were sent where. It is a pure function.
func Choose(kinds map[string][]Way, limits map[Place]Limit, use map[Place]Use, asks []Ask) (labels map[string]any, sent map[Way]int, err error) {
	use = maps.Clone(use)
	if use == nil {
		use = map[Place]Use{}
	}
	labels, sent = map[string]any{}, map[Way]int{}
	for _, a := range asks {
		ways := kinds[a.Kind]
		if len(ways) == 0 {
			return nil, nil, fmt.Errorf("job %q: there is no kind %q, only %s", a.Name, a.Kind, strings.Join(slices.Sorted(maps.Keys(kinds)), ", "))
		}
		list := []string{}
		for range max(1, a.Count) {
			way := ways[next(ways, limits, use)]
			u := use[way.Place]
			u.Jobs++
			u.Minutes += Assumed * way.Count
			use[way.Place] = u
			sent[way]++
			list = append(list, way.Label)
		}
		if a.Count == 0 {
			labels[a.Name] = list[0]
		} else {
			labels[a.Name] = list
		}
	}
	return labels, sent, nil
}

var line = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\s*:\s*([a-z0-9-]+)(?:\s*\*\s*([0-9]{1,4}))?$`)

// Parse reads a line for each job, such as "build: test", or "e2e: test * 3" for a matrix with three parts.
func Parse(text string) (asks []Ask, err error) {
	total := 0
	for l := range strings.Lines(text) {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		m := line.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("%.80q is not NAME: KIND, and not NAME: KIND * NUMBER", l)
		}
		a := Ask{Name: m[1], Kind: m[2]}
		if m[3] != "" {
			if a.Count, _ = strconv.Atoi(m[3]); a.Count == 0 {
				return nil, fmt.Errorf("job %q: need 1 or more parts", a.Name)
			}
		}
		if slices.ContainsFunc(asks, func(b Ask) bool { return a.Name == b.Name }) {
			return nil, fmt.Errorf("job %q is there twice", a.Name)
		}
		if total += max(1, a.Count); total > mostJobs {
			return nil, fmt.Errorf("more than %d jobs", mostJobs)
		}
		asks = append(asks, a)
	}
	if len(asks) == 0 {
		return nil, errors.New("no job is there; the input jobs needs a line like build: test for each")
	}
	return asks, nil
}
