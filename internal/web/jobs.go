package web

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// wanted is which jobs somebody wants to see in the list of all jobs. What is empty does not count.
type wanted struct {
	State      string // a result, or what a job without one does, or history.Lost
	Repository string
	Profile    string
	Where      string // a cloud of the fleet or a place outside it
	For        string // anyPR, or the text of a purpose
	Name       string // a part of it
}

// anyPR is the choice of the jobs for all pull requests.
const anyPR = "PR"

func wantedOf(r *http.Request) wanted {
	return wanted{State: r.FormValue("state"), Repository: r.FormValue("repository"), Profile: r.FormValue("profile"), Where: r.FormValue("where"), For: r.FormValue("for"), Name: strings.TrimSpace(r.FormValue("name"))}
}

func (w wanted) values() url.Values {
	q := url.Values{}
	for name, value := range map[string]string{"state": w.State, "repository": w.Repository, "profile": w.Profile, "where": w.Where, "for": w.For, "name": w.Name} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

func (w wanted) fits(j status.Job) bool {
	return (w.State == "" || w.State == state(j) || w.State == history.Lost && j.Lost) && (w.Repository == "" || w.Repository == j.Repository) && (w.Profile == "" || w.Profile == j.Profile) &&
		(w.Where == "" || w.Where == spot(j)) && (w.For == "" || w.For == purposeOf(j.Trigger, j.URL).Text || w.For == anyPR && j.Trigger.ForPR()) && strings.Contains(strings.ToLower(j.Name), strings.ToLower(w.Name))
}

// state is what a job is called in the filter. One that probably starts still waits, as far as anybody knows, and
// so does a workflow run without jobs.
func state(j status.Job) string {
	if j.Result == jobStarts || j.Result == noJobs {
		return jobWaits
	}
	return j.Result
}

// spot is where a job runs or ran, or empty if it has no VM yet.
func spot(j status.Job) string {
	if j.Place != "" {
		return j.Place
	}
	return j.Cloud
}

// allJobs is the page with the list of all jobs.
type allJobs struct {
	overview
	Wanted wanted
	List   jobRows // of all jobs, whatever is wanted
}

func (s *Server) jobs(w http.ResponseWriter, r *http.Request) {
	o := overview{Fleet: s.fleet(), Period: periodOf(r), SignedIn: s.signedIn(r), HasPast: s.Past != nil}
	o.Workflows = o.workflows()
	s.show(w, http.StatusOK, "jobs.html", allJobs{overview: o, Wanted: wantedOf(r), List: o.AllJobs()})
}

// Found is the list with only those jobs that fit.
func (p allJobs) Found() jobRows {
	found := p.List
	found.Rows = nil
	for _, j := range p.List.Rows {
		if p.Wanted.fits(j) {
			found.Rows = append(found.Rows, j)
		}
	}
	return found
}

// Filtered tells whether not all jobs are wanted.
func (p allJobs) Filtered() bool { return p.Wanted != wanted{} }

// Filters are the lists to choose from. They have what there is in the last 24 hours, and the usual states.
func (p allJobs) Filters() []filter {
	states := []string{jobWaits, jobRuns, "succeeded", "failed", "canceled", history.Lost}
	repositories, clouds, places, purposes := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, q := range p.Queues {
		if p.fits(q.Repository) {
			repositories[q.Repository] = true
		}
	}
	for _, j := range p.List.Rows {
		if one := state(j); one != "" && !slices.Contains(states, one) {
			states = append(states, one)
		}
		if p := purposeOf(j.Trigger, j.URL); p.Text != "" && !j.Trigger.ForPR() {
			purposes[p.Text] = true
		}
		if j.Repository != "" {
			repositories[j.Repository] = true
		}
		if j.Place != "" {
			places[j.Place] = true
		} else if j.Cloud != "" {
			clouds[j.Cloud] = true
		}
	}
	sorted := func(names map[string]bool) []string { return slices.SortedFunc(maps.Keys(names), byText) }
	some := func(name string) string {
		if name == anyPR {
			return "Pull requests"
		}
		return name
	}
	all := []filter{
		filter{Name: "state", Title: "State", Choices: choices(states, outcome)}.chosen(p.Wanted.State, ""),
		filter{Name: "where", Title: "Where", Choices: choices(append(sorted(clouds), sorted(places)...), cloudName)}.chosen(p.Wanted.Where, ""),
		filter{Name: "for", Title: "For", Choices: choices(append([]string{anyPR}, sorted(purposes)...), some)}.chosen(p.Wanted.For, ""),
		filter{Name: "repository", Title: "Repository", Choices: choices(sorted(repositories), p.Short)}.chosen(p.Wanted.Repository, ""),
	}
	if len(p.Profiles) > 1 || p.Wanted.Profile != "" {
		var profiles []string
		for _, one := range p.Profiles {
			profiles = append(profiles, one.Name)
		}
		all = append(all, filter{Name: "profile", Title: "Profile", Choices: choices(profiles, strings.Clone)}.chosen(p.Wanted.Profile, ""))
	}
	return all
}

// Scope is a link to the same page with or without the jobs outside the fleet. In the fleet there is none of a place outside it.
func (p allJobs) Scope(everywhere bool) string { return p.link(p.Period.Of(everywhere)) }

// Repos is a link to the same page with the jobs of only some repositories, or of all.
func (p allJobs) Repos(only string) string { return p.link(p.Period.Only(only)) }

// link leaves out what fits no job of the other page.
func (p allJobs) link(to period) string {
	w := p.Wanted
	p.Period = to
	if w.Repository != "" && !p.fits(w.Repository) {
		w.Repository = ""
	}
	if !to.Everywhere && p.Elsewhere != nil && (slices.Contains(p.Elsewhere.Places, w.Where) || slices.ContainsFunc(p.List.Rows, func(j status.Job) bool { return j.Place != "" && j.Place == w.Where })) {
		w.Where = ""
	}
	q := to.Choices()
	maps.Copy(q, w.values())
	if len(q) == 0 {
		return "jobs"
	}
	return "jobs?" + q.Encode()
}
