package web

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// jobFlow is the way of "Where new jobs go" that a job took, by the name of its kind.
type jobFlow struct {
	Kind  string // several if it is not known which one, or empty
	Title string
	Kinds string // the same as Kind, with commas between them
	Place string // where it went, as in the template "ways"
	Note  string // why there are several kinds
}

// flows finds the way of each job. A workflow names its jobs when it asks, but GitHub does not say which job has got which name. What is known is where
// each kind of job of a run was sent.
type flows struct {
	answers map[string][]status.Answer // by workflow run, the oldest first
	names   map[sentTo]map[string]bool // the jobs that are there
	ways    map[string]string          // by kind, in words
}

// sentTo are the jobs of an answer that went to one place with one label.
type sentTo struct {
	url    string
	answer int
	place  string
	fleet  bool
	label  string // empty in the fleet
}

// flows looks at all jobs that the page knows. It is needed once for each list.
func (o overview) flows() flows {
	f := flows{map[string][]status.Answer{}, map[sentTo]map[string]bool{}, map[string]string{}}
	if o.Route == nil {
		return f
	}
	for _, a := range o.Route.Answers {
		f.answers[a.URL] = append(f.answers[a.URL], a)
	}
	for _, k := range o.Route.Kinds {
		text := ""
		for i, w := range k.Ways {
			switch {
			case i == 0:
			case w.Step == k.Ways[i-1].Step:
				text += " or "
			default:
				text += ", then "
			}
			text += w.Name
			if w.Paid {
				text += " (also paid)"
			}
		}
		f.ways[k.Name] = text
	}
	current, ended := o.Current, o.Ended
	if e := o.Elsewhere; e != nil {
		current, ended = slices.Concat(current, e.Current), slices.Concat(ended, e.Ended)
	}
	add := func(j status.Job, queued time.Time) {
		if at, ok := f.sentTo(j, queued); ok {
			if f.names[at] == nil {
				f.names[at] = map[string]bool{}
			}
			f.names[at][j.Name] = true
		}
	}
	for _, j := range current {
		queued := j.Queued
		if !j.Started.IsZero() {
			queued = j.Started.Add(-j.Waited)
		}
		add(status.Job{Name: j.Name, Profile: j.Profile, Place: j.Place, Machine: j.Machine, URL: j.URL}, queued)
	}
	for _, j := range ended {
		add(j, j.Ended.Add(-j.Ran-j.Waited))
	}
	return f
}

// sentTo says with which jobs of an answer a job may have been sent. A run that was repeated as a whole has asked again, so the last answer before the
// job counts.
func (f flows) sentTo(j status.Job, queued time.Time) (at sentTo, ok bool) {
	const margin = 2 * time.Second // the clock of GitHub is another one
	url := runOf(j.URL)
	answers := f.answers[url]
	if url == "" || len(answers) == 0 {
		return at, false
	}
	at = sentTo{url: url, place: j.Place, label: j.Machine}
	if j.Place == "" {
		at.place, at.fleet, at.label = j.Profile, true, ""
	}
	for i, a := range answers {
		if !a.At.After(queued.Add(margin)) {
			at.answer = i
		}
	}
	return at, true
}

// of returns the way of a job in a list. Where it is not sure it says so, or nothing.
func (f flows) of(j status.Job) (flow jobFlow) {
	flow.Title = "Not known: its workflow did not ask where it should run, or nobody remembers the answer"
	queued := j.Ended // that of a job that waits
	switch j.Result {
	case jobWaits, jobStarts, noJobs:
	case jobRuns:
		queued = queued.Add(-j.Waited)
	default:
		queued = queued.Add(-j.Ran - j.Waited)
	}
	at, ok := f.sentTo(j, queued)
	if !ok {
		return flow
	}
	var here []status.Sent // what was sent to the place of this job
	for _, s := range f.answers[at.url][at.answer].Jobs {
		if s.Place == at.place && s.Fleet == at.fleet && (s.Fleet || s.Label == at.label) {
			here = append(here, s)
		}
	}
	var kinds []string
	for _, s := range here {
		if sameName(s.Name, j.Name) {
			kinds = append(kinds, s.Kind)
		}
	}
	if len(kinds) == 0 { // it is one of those whose names are not there
		left, nameless := 0, 0
		found := map[string]bool{}
		for name := range f.names[at] {
			known := false
			for _, s := range here {
				if sameName(s.Name, name) {
					found[s.Name], known = true, true
				}
			}
			if !known {
				nameless++
			}
		}
		for _, s := range here {
			if !found[s.Name] {
				left += s.Jobs
				kinds = append(kinds, s.Kind)
			}
		}
		if nameless > left { // some went there without asking, and this may be one of them
			return flow
		}
	}
	slices.Sort(kinds)
	if kinds = slices.Compact(kinds); len(kinds) == 0 {
		return flow
	}
	flow.Kind, flow.Kinds, flow.Title = strings.Join(kinds, " or "), strings.Join(kinds, ", "), ""
	if flow.Place = at.place; at.fleet {
		flow.Place = "profile " + at.place
	}
	for i, k := range kinds {
		if i > 0 {
			flow.Title += "; "
		}
		flow.Title += k
		if way := f.ways[k]; way != "" {
			flow.Title += ": " + way
		}
	}
	if len(kinds) > 1 {
		flow.Note = "To know which one, give its line in the input jobs the name that the job has at GitHub"
		flow.Title += ". " + flow.Note
	}
	return flow
}

// sameName tells whether a workflow probably means this job. "integration-tests" is "Integration tests", and "e2e" is "e2e (1)" and "e2e / browser".
func sameName(asked, name string) bool {
	letters := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, s)
	}
	name = history.JobOf(name)
	caller, _, _ := strings.Cut(name, " / ")
	asked = letters(asked)
	return asked == letters(name) || asked == letters(caller)
}

// Flow is that of a job in the list.
func (r jobRows) Flow(j status.Job) jobFlow { return r.flows.of(j) }

// Link has the repository too, which has no column of its own.
func (r jobRows) Link(j status.Job) jobLink {
	l := r.overview.Link(j)
	l.Repository = r.Short(j.Repository)
	return l
}
