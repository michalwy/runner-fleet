// Package history keeps the jobs and VMs of the past in a database, for the statistics and for nothing else. No decision depends on it, and
// nothing waits for it.
package history

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// Store is where the past is kept.
type Store interface {
	// Migrate brings the store to what this version needs. It has to succeed once before Save. It may take long.
	Migrate(ctx context.Context) error
	// Save adds jobs that ended and VMs. What is there already is completed: something that is not known does not replace what was known.
	Save(ctx context.Context, jobs []status.Job, vms []VM) error
	// SaveGone adds when the cloud took back VMs that are saved, and the VMs that it had no capacity for.
	SaveGone(ctx context.Context, taken map[string]time.Time, refused []status.Refused) error
	// SavePrices adds what Spot VMs cost. A price that is there already, or that is the same as the one before it, changes nothing.
	SavePrices(ctx context.Context, lines map[status.Machine][]status.PriceChange) error
	// SaveAnswers adds what workflow runs were told about where their jobs run. One that is there already changes nothing.
	SaveAnswers(ctx context.Context, answers []status.Answer) error
	// SaveElsewhere adds jobs that did not run in the fleet, and until when each repository was read. All or nothing.
	// Public corrects the jobs of a repository that an earlier version has saved without a look whether they were free.
	SaveElsewhere(ctx context.Context, jobs []status.Job, read map[string]time.Time, public map[string]bool) error
	// Settle gives the jobs outside the fleet that had no place of their own the one that the configuration has for them now.
	Settle(ctx context.Context, unknown string, find Finder) error
	// Elsewhere returns what SaveElsewhere has saved. The jobs are those that ended since a time.
	Elsewhere(ctx context.Context, since time.Time) ([]status.Job, map[string]time.Time, error)
	// Forget removes what ended before a time.
	Forget(ctx context.Context, before time.Time) error
	Report(ctx context.Context, q Query) (*Report, error)
	// Machines returns what became of the VMs of each kind in some time, and since when it is known which were taken or refused; zero: not yet.
	Machines(ctx context.Context, from, to time.Time) ([]VMs, time.Time, error)
	// Spent returns the sum of what Machines does, and when the first VM was created that is still known; zero: none.
	Spent(ctx context.Context, from, to time.Time) (VMs, time.Time, error)
	// Hourly returns what the VMs cost in each hour in UTC, without those hours that cost nothing.
	Hourly(ctx context.Context, from, to time.Time) ([]Hour, error)
	// Day returns what the page about now shows of the 24 hours before, and the prices that SavePrices has saved.
	Day(ctx context.Context, now time.Time) (status.Past, error)
}

// Finder returns the place of a job by its label and the name of its runner, or nothing, and the price of a minute there. Nil: nobody knows it.
type Finder func(machine, runner string) (place string, price *float64)

// VM is one that exists or existed.
type VM struct {
	Name, Profile, Variant string
	status.Machine
	Slots         int
	Price         float64 // USD for each hour; 0 if it is not known
	JobTime       float64 // the same
	Created, Seen time.Time
}

// JobID is what all runs of a job have in common.
type JobID struct{ Repository, Workflow, Name string }

// By is what the groups of a report are.
type By string

// The groups that there are.
const (
	ByJob        By = "job"
	ByRepository By = "repository"
	ByMachine    By = "machine"
	ByPlace      By = "place"
)

// Query says which jobs count. Empty fields count all.
type Query struct {
	From, To time.Time     // when they ended
	Step     time.Duration // of Report.Steps
	By       By

	Where                      string // Fleet, or the name of a place elsewhere
	Repository, Cloud, Machine string
	Result                     string // or Lost
	Job                        JobID

	// Other is the time to compare with. Without it, it is as much time before.
	Other Span
}

// Span is a time from a moment to another one, which is not in it any more.
type Span struct{ From, To time.Time }

// Lost is a result that GitHub does not know: the VM was taken away.
const Lost = "lost"

// Fleet is the choice of the jobs that ran in the fleet.
const Fleet = "fleet"

// All tells whether the query is about all jobs of some VMs, so that their costs can be compared.
func (q Query) All() bool {
	return (q.Where == "" || q.Where == Fleet) && q.Repository == "" && q.Result == "" && q.Job == JobID{}
}

// Before is the same query for the time to compare with.
func (q Query) Before() Query {
	if other := q.Other; other != (Span{}) {
		q.From, q.To, q.Other = other.From, other.To, Span{}
		return q
	}
	q.From, q.To = q.From.Add(-q.To.Sub(q.From)), q.From
	return q
}

// Numbers are about some jobs. Times are in seconds and money is in USD.
type Numbers struct {
	Jobs, Succeeded, Failed, Lost int
	// The middle value, and what one of ten exceeds. Only jobs that succeeded count for Ran. 0 if nothing is known.
	Waited, LongWait, Ran, LongRun float64
	Cost                           float64
	Priced                         int     // jobs that cost something, if it is known how much
	Free                           int     // jobs that cost nothing
	Included                       int     // jobs on free minutes of their place; they are neither in Priced nor in Free
	Saved                          float64 // what those would have cost

	// Those that did not run in the fleet are in the numbers above too.
	Elsewhere     int
	ElsewhereCost float64
	FleetWaited   float64 // Waited without them

	// What the jobs used that succeeded and of which it is known: the middle value, and what one of twenty exceeds.
	WithUsage          int
	CPUs, HighCPUs     float64 // processors that a job kept busy on average
	Memory, HighMemory float64 // bytes, as status.Usage.Memory
}

// Each is the cost of a job, or 0.
func (n Numbers) Each() float64 { return n.Cost / float64(max(1, n.Priced)) }

// FailedPart is the part of the jobs that failed.
func (n Numbers) FailedPart() float64 { return float64(n.Failed) / float64(max(1, n.Jobs)) }

// Step is a part of the time of a report.
type Step struct {
	Start time.Time
	Numbers
}

// Spot is a cloud of the fleet, or a place elsewhere.
type Spot struct{ Cloud, Place string }

// Group is a job, a repository, a machine or a place.
type Group struct {
	JobID                 // of a repository only that
	Place          string // of a machine or a place; empty for the fleet
	Cloud, Machine string
	Spots          []Spot // where its jobs ran
	Numbers
	Change  float64   // of the run time of the same jobs on the same machines, as a factor; 0 if it is not known
	Trend   []float64 // Ran of each step; 0 if there is none
	JobTime float64   // of a machine, as the configuration had it
	// Measured is JobTime as the same jobs show it. The machine with most jobs is right by definition.
	Measured float64
}

// Job is one that ended.
type Job = status.Job

// Report is the answer to a query.
type Report struct {
	Since       time.Time // the first job of all; zero if there is none
	Now, Before Numbers
	Change      float64 // as in Group
	Steps       []Step  // those with jobs
	Groups      []Group
	Machines    []Group // for a query about one job: how it does on each of them
	Last        []Job
	Slowest     []Job     // for a query about one job
	VMCost      float64   // of all VMs of the query, whatever they did; only for Query.All
	Unpriced    int       // of these VMs that have no known price
	VMs         []VMs     // the same VMs by their kind; only for Query.All
	GoneSince   time.Time // since when it is known which were taken or refused; zero: not yet

	// What can be chosen in this time.
	Repositories, Clouds, MachineTypes []string
	Places                             []string // elsewhere
	Jobs                               []JobID

	places map[place]middle
}

// Idle is what VMs cost while they or some of their slots had nothing to do.
func (r *Report) Idle() float64 { return max(0, r.VMCost-(r.Now.Cost-r.Now.ElsewhereCost)) }

var part = regexp.MustCompile(`\s*\(\d+(\s*[/,]\s*\d+)*\)$`)

// JobOf returns the name of a job without the number of its part, so that test (1/4) and test (2/4) are the same job.
func JobOf(name string) string {
	if short := part.ReplaceAllString(name, ""); short != "" {
		return short
	}
	return name
}

// vmOf returns the VM of a runner, whose name it begins with.
func vmOf(runner string) string {
	if i := strings.LastIndexByte(runner, '-'); i > 0 {
		return runner[:i]
	}
	return runner
}
