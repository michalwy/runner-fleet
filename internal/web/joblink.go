package web

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// jobLink is the name of a job in a list: it leads to the page of the job, and a small icon beside it to the run at GitHub.
type jobLink struct {
	Name       string // empty: GitHub has not said it yet
	URL        string // of the run at GitHub, or empty
	Page       string // of the job, or empty if it is not known which one it is
	Repository string // before the name, or empty
	Own        bool   // there are such pages; without a database the name itself leads to GitHub
}

// workflows finds the workflow of a job that GitHub has not told yet: from another job of the same run, or from earlier runs of the job.
type workflows struct {
	ofRun map[string]string
	ofJob map[history.JobID]string // without the workflow in the key; empty if there are several
}

// workflows looks at all jobs that the page knows. It is needed once for each page.
func (o overview) workflows() workflows {
	w := workflows{map[string]string{}, map[history.JobID]string{}}
	add := func(url, repository, name, workflow string) {
		if workflow == "" {
			return
		}
		if url != "" {
			w.ofRun[runOf(url)] = workflow
		}
		id := history.JobID{Repository: repository, Name: history.JobOf(name)}
		if before, ok := w.ofJob[id]; ok && before != workflow {
			workflow = ""
		}
		w.ofJob[id] = workflow
	}
	current, ended := o.Current, o.Ended
	for range 2 {
		for _, j := range current {
			add(j.URL, j.Repository, j.Name, j.Workflow)
		}
		for _, j := range ended {
			add(j.URL, j.Repository, j.Name, j.Workflow)
		}
		if o.Elsewhere == nil {
			break
		}
		current, ended = o.Elsewhere.Current, o.Elsewhere.Ended
	}
	return w
}

// runOf is the address of the workflow run that a job belongs to.
func runOf(url string) string {
	run, _, _ := strings.Cut(url, "/job/")
	return run
}

// of returns the workflow of a job, or nothing if it is not known.
func (w workflows) of(repository, workflow, name, url string) string {
	return cmp.Or(workflow, w.ofRun[runOf(url)], w.ofJob[history.JobID{Repository: repository, Name: history.JobOf(name)}])
}

// jobLink makes the link of a job. The parts of a matrix have the same page.
func (o overview) jobLink(repository, workflow, name, url string) jobLink {
	l := jobLink{Name: name, URL: url, Own: o.HasPast}
	if w := o.Workflows.of(repository, workflow, name, url); o.HasPast && name != "" && w != "" {
		l.Page = pageOf(eras[usual].Name, history.JobID{Repository: repository, Workflow: w, Name: history.JobOf(name)})
	}
	return l
}

// pageOf is the address of the page of a job.
func pageOf(last string, id history.JobID) string {
	return view{Last: last, By: string(history.ByJob), Job: jobKey(id)}.link()
}

// Link is that of a job in a list.
func (o overview) Link(j status.Job) jobLink {
	if j.Result == noJobs { // it is the name of a workflow, which has no page
		return jobLink{Name: j.Name, URL: j.URL}
	}
	return o.jobLink(j.Repository, j.Workflow, j.Name, j.URL)
}

// LinkOf is that of the job of a runner.
func (o overview) LinkOf(r status.Runner) jobLink {
	return o.jobLink(r.Repository, r.Workflow, r.Job, r.URL)
}

// Link is that of a job in the statistics. The page of the job is about the same time.
func (p pastRows) Link(j history.Job) jobLink {
	l := jobLink{Name: cmp.Or(j.Name, "no name"), URL: j.URL, Own: true}
	if j.Name != "" && !p.One {
		l.Page = pageOf(p.Era, history.JobID{Repository: j.Repository, Workflow: j.Workflow, Name: history.JobOf(j.Name)})
	}
	return l
}

// Going are the runs of the job of this page that wait or go on now. The database knows only those that have ended. They are not there if the page is
// about another time, or only about some of the jobs.
func (p statistics) Going() (all []status.Job) {
	id, v := p.Job(), p.View
	if id.Name == "" || v.Machine != "" || v.Cloud != "" || v.Outcome != "" || v.Where != "" || p.query.To.Before(p.Fleet.Now) {
		return nil
	}
	o := p.overview
	o.Period.Everywhere, o.Period.Repos = true, ""
	for _, j := range o.jobs(0, math.MaxInt, math.MaxInt).Rows {
		if j.Result != noJobs && j.Repository == id.Repository && history.JobOf(j.Name) == id.Name && o.Workflows.of(j.Repository, j.Workflow, j.Name, j.URL) == id.Workflow {
			for _, v := range o.VMs {
				if j.Machine == "" && slices.ContainsFunc(v.Runners, func(r status.Runner) bool { return r.Name == j.Runner }) {
					j.Machine = v.Type
				}
			}
			all = append(all, j)
		}
	}
	return all
}

// Runs are the last ones of the job of this page, with those that have not ended.
func (p statistics) Runs() pastRows { return p.Rows(slices.Concat(p.Going(), p.Last)) }
