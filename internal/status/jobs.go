package status

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// Results are those that GitHub usually reports.
var Results = []string{"succeeded", "failed", "canceled"}

// AllResults returns the usual results and those that occurred besides.
func AllResults(finished map[string]int) []string {
	unusual := slices.DeleteFunc(slices.Sorted(maps.Keys(finished)), func(r string) bool { return slices.Contains(Results, r) })
	return slices.Concat(Results, unusual)
}

// Job is one that ended.
type Job struct {
	Name       string
	Workflow   string // its name, once GitHub has said it
	Repository string
	Profile    string
	Runner     string // only this job had it
	Cloud      string // where the runner was
	URL        string // of the workflow run
	Trigger    Trigger
	Result     string
	Ended      time.Time
	Waited     time.Duration // for a runner; 0 if it is not known
	Ran        time.Duration // the same
	Cost       float64       // USD, its part of the VM; 0 if it is not known
	Lost       bool          // with its VM. GitHub calls most of these failed
	Repeated   bool          // because it was lost
	GivenUp    bool          // lost more often than max_retries

	// Only of a job elsewhere. It has no profile and no cloud.
	ID    int64  // at GitHub
	Place string // where it ran

	Free   bool // it cost nothing, whatever the price
	Unsure bool // an earlier version did not look whether it was free

	Included bool    // it ran on free minutes of the place, which it took from those of the month. Then Cost is 0
	Saved    float64 // USD that it would have cost without them

	Usage Usage // only of a job of the fleet

	Machine string // the kind of VM, or elsewhere the label that it asked for; only the history knows that of the fleet
}

// Usage is what a job used, with its Docker and the start of its runner: cloud.Usage. What is not known is 0.
type Usage struct {
	CPU       float64 // seconds of all processors together
	CPUWait   float64 // seconds in which something in the job waited for a processor
	Memory    int64   // the most that the kernel could not take back, in bytes: processes and files in memory at the same moment
	Processes int64
	Files     int64 // in memory; 0 is known if Processes is
	WithCache int64 // with copies of files on the disk
	Written   int64 // bytes to the disk
}

// CPUs is how many processors the job kept busy on average, or 0.
func (j Job) CPUs() float64 {
	if j.Ran <= 0 {
		return 0
	}
	return j.Usage.CPU / j.Ran.Seconds()
}

// GitHubPlace is the place of the runners that GitHub hosts.
const GitHubPlace = "GitHub"

// StandardRunners are the labels of those runners of GitHub that are free in a public repository. The larger ones have other names and never are. It is a
// regular expression for Go and for PostgreSQL.
const StandardRunners = `^(ubuntu-(latest|slim|[0-9.]+)(-arm)?|windows-(latest|[0-9]+)(-vs[0-9]+)?(-arm)?|macos-(latest|[0-9]+)(-intel)?|xcode-[0-9]+)$`

// Jobs are those that ended in the last 24 hours.
type Jobs struct {
	byRunner map[string]Job
}

// Finish adds a job that this controller saw. It knows better than what somebody else remembered.
func (j *Jobs) Finish(job Job) {
	if j.byRunner == nil {
		j.byRunner = map[string]Job{}
	}
	j.byRunner[job.Runner] = job
}

// Learn adds what GitHub says later than the end of a job, if it has ended already. 0 and nothing mean that it is not known.
func (j *Jobs) Learn(runner string, waited time.Duration, workflow string) {
	if job, known := j.byRunner[runner]; known {
		job.Waited, job.Workflow = cmp.Or(waited, job.Waited), cmp.Or(workflow, job.Workflow)
		j.byRunner[runner] = job
	}
}

// Fill adds jobs that are not known yet.
func (j *Jobs) Fill(jobs []Job) {
	for _, job := range jobs {
		if _, known := j.byRunner[job.Runner]; !known {
			j.Finish(job)
		}
	}
}

// Last returns all, the newest first.
func (j *Jobs) Last(now time.Time) []Job {
	var all []Job
	for name, job := range j.byRunner {
		if now.Sub(job.Ended) >= Remembered {
			delete(j.byRunner, name)
			continue
		}
		all = append(all, job)
	}
	slices.SortFunc(all, func(a, b Job) int { return cmp.Or(b.Ended.Compare(a.Ended), cmp.Compare(a.Runner, b.Runner)) })
	return all
}

// Count is what happened to some jobs.
type Count struct {
	Finished map[string]int `json:"finished,omitempty"` // by result
	Lost     int            `json:"lost"`               // with their VM; most of them are in failed too
	Repeated int            `json:"repeated"`           // because they were lost
	GivenUp  int            `json:"given_up"`           // lost more often than max_retries
	// The averages are in seconds, and 0 if nothing is known.
	Waited float64 `json:"average_wait_seconds"`
	Ran    float64 `json:"average_run_seconds"`
	Cost   float64 `json:"average_cost_usd,omitempty"` // of the jobs whose cost is known
}

// CountJobs counts.
func CountJobs(jobs []Job) Count {
	c := Count{Finished: map[string]int{}}
	waited, ran, paid := 0, 0, 0
	for _, j := range jobs {
		c.Finished[j.Result]++
		c.Lost += one(j.Lost)
		c.Repeated += one(j.Repeated)
		c.GivenUp += one(j.GivenUp)
		c.Waited, waited = c.Waited+j.Waited.Seconds(), waited+one(j.Waited > 0)
		c.Ran, ran = c.Ran+j.Ran.Seconds(), ran+one(j.Ran > 0)
		c.Cost, paid = c.Cost+j.Cost, paid+one(j.Cost > 0)
	}
	c.Waited, c.Ran = c.Waited/float64(max(1, waited)), c.Ran/float64(max(1, ran))
	c.Cost /= float64(max(1, paid))
	return c
}

func one(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Ended counts the jobs with any result.
func (c Count) Ended() (n int) {
	for _, m := range c.Finished {
		n += m
	}
	return n
}

// Of counts the jobs with one result.
func (c Count) Of(result string) int { return c.Finished[result] }

// Others counts the jobs with an unusual result.
func (c Count) Others() int {
	n := c.Ended()
	for _, result := range Results {
		n -= c.Of(result)
	}
	return n
}
