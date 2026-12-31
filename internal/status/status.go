// Package status is what the controller knows at one moment, as plain data. The metrics, the status page and the MCP server read
// only this, so none of them can change anything.
package status

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

// Fleet is everything.
type Fleet struct {
	Name string    `json:"name"`
	Now  time.Time `json:"now"`
	// Active means that this controller has a session with GitHub and knows the VMs. Without it nothing is decided: it starts,
	// another controller works, or GitHub or the cloud does not answer.
	Active bool `json:"active"`
	// WaitsFor is the repository and profile whose session with GitHub somebody else has, while this controller waits to take over.
	WaitsFor string `json:"waits_for_session,omitempty"`
	// Starting says that this controller has just started and does not know yet what the one before it knew.
	Starting bool `json:"starting,omitempty"`
	DryRun   bool `json:"dry_run,omitempty"` // the jobs are real, the VMs and runners are not
	MaxVMs   int  `json:"max_vms"`
	// SoftMaxVMs and SoftMaxWait are for the variants that have none of their own: see there.
	SoftMaxVMs  int           `json:"soft_max_vms,omitempty"`
	SoftMaxWait time.Duration `json:"-"`
	VMHours     float64       `json:"vm_hours_last_24h"` // of all VMs that are known
	// AssumedHours count for the limit too. They stand for a time of which nobody knows which VMs existed.
	AssumedHours float64 `json:"vm_hours_assumed,omitempty"`
	// HoursProblem says why VMHours may lack some, or nothing if they are complete.
	HoursProblem string  `json:"vm_hours_incomplete_because,omitempty"`
	MaxVMHours   float64 `json:"max_vm_hours_per_day"`
	// NoVariant is the part of VMHours that is in no variant, because nobody knows of which variant the VMs were.
	NoVariant     float64   `json:"vm_hours_of_unknown_variant,omitempty"`
	CloudAnswered time.Time `json:"cloud_answered,omitzero"` // the last list of the VMs
	Clouds        []Cloud   `json:"clouds,omitempty"`
	Settings      []Setting `json:"changeable_settings,omitempty"`
	// PriceProblems say of which clouds not all prices are known, or only old ones.
	PriceProblems []PriceProblem `json:"price_problems,omitempty"`
	Costs         Costs          `json:"estimated_cost_last_24h"`
	Queues        []Queue        `json:"queues"`
	Profiles      []Profile      `json:"profiles"`
	VMs           []VM           `json:"vms"`
	// Current are the jobs that wait or run now: first those that wait, and of both the newest first. GitHub tells the names of waiting jobs
	// only when it is asked, so some may be missing for a while.
	Current []Current `json:"current_jobs"`
	// LongestWait is that of the jobs that got a runner in the last 10 minutes.
	LongestWait time.Duration `json:"-"`
	History     []Point       `json:"-"` // the oldest first
	Starts      []Start       `json:"-"` // of the same time, in any order
	// Ended are the jobs that ended in the last 24 hours, the newest first. They are complete since EndedFrom, and EndedProblem says why not
	// for longer.
	Ended        []Job     `json:"-"`
	EndedFrom    time.Time `json:"last_24h_complete_from,omitzero"`
	EndedProblem string    `json:"last_24h_incomplete_because,omitempty"`
	// EndedAsked says that GitHub is being asked for them, so they will be complete soon.
	EndedAsked bool `json:"-"`

	// Elsewhere are the jobs of the same repositories outside the fleet, or nil if nobody looks. Nothing else here counts them.
	Elsewhere *Elsewhere `json:"elsewhere,omitempty"`

	// Route is where jobs were sent that asked, or nil if none can ask.
	Route *Route `json:"route,omitempty"`

	// Prices are those of Spot VMs in the last 30 days, without what the configuration adds.
	Prices map[Machine]PriceLine `json:"-"`

	// Taken says when the cloud took VMs back in the last 24 hours, and Refused are those that it had no capacity for. A new controller does not
	// know the latter of the one before.
	Taken   map[string]time.Time `json:"-"`
	Refused []Refused            `json:"-"`
}

// Route is what the controller knows about the places that it sends jobs to.
type Route struct {
	Label  string       `json:"label"`
	Places []RoutePlace `json:"places"`
	Kinds  []RouteKind  `json:"kinds"`
	Failed int          `json:"failed_answers"` // questions since the start that could not be answered
	// Repositories are those whose workflows may ask.
	Repositories []string `json:"repositories"`
	// Starting means that the controller has just started, so it is normal that a use is not known yet.
	Starting bool `json:"starting,omitempty"`
	// Answers are what workflow runs were told in the last AnswersFor, the oldest first.
	Answers []Answer `json:"-"`
}

// RouteKind is a kind of job with its places in order.
type RouteKind struct {
	Name   string     `json:"name"`
	Ways   []RouteWay `json:"places"`
	GoesTo string     `json:"next_job_goes_to"` // as things are now
	Now    int        `json:"-"`                // which of Ways that is
	// Repositories are the only ones whose workflows may ask with it. Empty: all that may ask.
	Repositories []string `json:"only_for,omitempty"`
}

// RouteWay is one of them.
type RouteWay struct {
	Name  string `json:"name"`
	Fleet bool   `json:"fleet,omitempty"`
	Label string `json:"runs_on"`
	Step  int    `json:"step"` // the position in the order, from 1; places with the same one share the jobs
	// CountsAs is how many minutes the place counts for one of the clock with this label.
	CountsAs float64 `json:"a_minute_counts_as"`
	Full     Full    `json:"gets_no_job_because,omitempty"` // now; a label that counts more may have no room where another one has
	// Paid means that jobs of this kind go there also when its limits are reached, if no other place has room.
	Paid bool `json:"may_be_paid,omitempty"`
	Past Full `json:"past_its_limits_because,omitempty"` // now, instead of Full if it gets jobs all the same
}

// Full says why a place gets no job now.
type Full string

// The reasons. The first one that holds counts.
const (
	FullUnknown Full = "use not known"
	FullMinutes Full = "minutes of the month used up"
	FullJobs    Full = "too many jobs at once"
)

// RoutePlace is one of them: a profile of the fleet, or a place elsewhere. How much it has is only counted if it has a limit.
type RoutePlace struct {
	Name       string  `json:"name"`
	Fleet      bool    `json:"fleet,omitempty"` // it is a profile
	Sent       int     `json:"jobs_sent_since_start"`
	Limited    bool    `json:"limited"`
	Jobs       int     `json:"jobs,omitempty"` // that wait or run there, or were sent and are not seen yet
	MaxJobs    int     `json:"max_jobs,omitempty"`
	Minutes    float64 `json:"minutes_this_month,omitempty"` // of all jobs there, with an assumption for those that have not ended
	MaxMinutes float64 `json:"max_minutes_per_month,omitempty"`
	// Weighted means that the minutes are not those of the clock for all machines there, but as the place counts them.
	Weighted bool `json:"minutes_as_the_place_counts_them,omitempty"`
	// Unknown says why a limit cannot be checked now. No job is sent there until then.
	Unknown string `json:"unknown_because,omitempty"`
	Full    Full   `json:"gets_no_job_because,omitempty"` // now; empty if it has room for one of its labels
}

// Minutes are those of the jobs elsewhere that ended in a time, by kind.
type Minutes struct {
	Place, Machine string
	Free           bool // as in Job
	Minutes        float64
}

// PriceLine is what a kind of Spot VM cost, the oldest first. The first price may be from before the time that somebody asks for.
type PriceLine struct {
	Changes []PriceChange
	// Own means that the cloud does not tell its earlier prices, so nobody else remembers them.
	Own bool
}

// PriceChange is a price in USD for each hour. It holds until the next one.
type PriceChange struct {
	At  time.Time
	USD float64
}

// Refused is a VM that was wanted, but the cloud had no capacity for it.
type Refused struct {
	VM, Profile, Variant string
	Machine
	At time.Time
}

// Elsewhere is what the repositories do outside the fleet.
type Elsewhere struct {
	Current []Current `json:"current_jobs"` // in the order of those of the fleet
	// Jobless are the workflow runs that wait at GitHub and have no job yet, the newest first. Nobody can say where their jobs will run.
	Jobless []Run `json:"runs_without_jobs,omitempty"`
	Ended   []Job `json:"-"` // in the last 24 hours, the newest first
	// Unread is how many workflow runs of this time are still to be looked at, and Problem says why nothing is read at all.
	Unread  int    `json:"unread_runs,omitempty"`
	Problem string `json:"problem,omitempty"`
	Priced  bool   `json:"-"` // the configuration has a price
	// Places are those of the configuration and GitHub's own runners. A job that fits nowhere has another one.
	Places []string `json:"-"`
	// Read says until when all workflow runs of a repository that ended were read.
	Read map[string]time.Time `json:"-"`
	// Open are the addresses of the workflow runs that go on, or whose last jobs are not read yet.
	Open  map[string]bool `json:"-"`
	Calls []Calls         `json:"-"` // to GitHub, by repository
	Left  []Left          `json:"-"` // of the fleet's own App; without those that are not known
	// Public tells of each repository in which something ran if everybody can see it.
	Public map[string]bool `json:"-"`
	// Watched are the repositories that cannot use the fleet. Only looks at them has a meaning: nil if the configuration wants none.
	Watched []string `json:"-"`
}

// Run is a workflow run without jobs.
type Run struct {
	Workflow   string    `json:"workflow"`
	Repository string    `json:"repository"`
	URL        string    `json:"url"`
	Trigger    Trigger   `json:"trigger,omitzero"`
	Since      time.Time `json:"since"`
}

// Left is how many calls GitHub allows an installation of the fleet's own App until a time.
type Left struct {
	Owner string // of the repositories
	Calls int
	Until time.Time
}

// Calls are the questions about the workflow runs of a repository since the start.
type Calls struct {
	Repository string
	Changed    int // the answer was new, or there was none
	Same       int // the answer was still the same, so GitHub should not count the question
	// Left is how many calls GitHub allowed after the last one, until a time. It is that of the App's installation, so the fleet's own calls are in
	// it too. Without a time it is not known.
	Left  int
	Until time.Time
}

// Cloud is one where the fleet has VMs.
type Cloud struct {
	Name     string    `json:"name"`
	Answered time.Time `json:"answered,omitzero"` // the last list of its VMs; zero: none since the start
	MaxVMs   int       `json:"max_vms,omitempty"` // 0: only that of the fleet counts
	Cost     float64   `json:"cost_usd_since_start"`
	// Problem is why it has not answered since then, if that is long ago.
	Problem string    `json:"does_not_answer_because,omitempty"`
	Since   time.Time `json:"does_not_answer_since,omitzero"`
	Effect  string    `json:"which_means,omitempty"`
	// Unknown is how many VMs count for max_vms because they may exist there. It is 0 if the whole fleet waits for the cloud.
	Unknown int `json:"unknown_vms_counted,omitempty"`
}

// PriceProblem says why a cloud does not say what its VMs cost.
type PriceProblem struct {
	Cloud  string    `json:"cloud"`
	Since  time.Time `json:"since,omitzero"`
	Reason string    `json:"reason"` // in a few words
}

// Setting is one that a person may change while the fleet runs.
type Setting struct {
	Name          string `json:"name"`          // where it is in the configuration
	Value         string `json:"value"`         // that counts
	Configuration string `json:"configuration"` // what the configuration says
	Problem       string `json:"problem,omitempty"`
}

// Changed tells whether a person changed it.
func (s Setting) Changed() bool { return s.Value != s.Configuration }

// Jobs counts those of all queues.
func (f Fleet) Jobs() (waiting, running int) {
	for _, q := range f.Queues {
		waiting += q.AllWaiting()
		running += q.Running
	}
	return waiting, running
}

// Queue is where the jobs of one repository for one profile arrive.
type Queue struct {
	Repository string `json:"repository"`
	Profile    string `json:"profile"`
	Priority   int    `json:"priority"`  // the higher one goes first
	Listening  bool   `json:"listening"` // to GitHub
	Paused     bool   `json:"paused"`    // because the repository is public
	Waiting    int    `json:"waiting"`   // jobs that GitHub has assigned and that do not run yet
	// Held are more jobs that wait. GitHub keeps them back because the fleet has no room for them.
	Held int `json:"held_back"`
	// ForSlot are those of Waiting for which there is no new VM yet, because they would not fill it and other VMs will have room.
	ForSlot int `json:"waiting_for_slot"`
	// AtSoftLimit are those of Waiting that have not waited long enough for a VM above the soft limit.
	AtSoftLimit int `json:"waiting_at_soft_limit"`
	Running     int `json:"running"`
	// Missing are jobs whose runner is gone. GitHub still believes for some minutes that they run.
	Missing  int       `json:"missing"`
	Answered time.Time `json:"github_answered,omitzero"`
	Totals   Totals    `json:"totals"`
	Day      Count     `json:"last_24h"`
	Cost     float64   `json:"estimated_cost_usd_last_24h,omitempty"` // of its jobs, those that run included
}

// AllWaiting counts the jobs that wait, whether GitHub has assigned them or not.
func (q Queue) AllWaiting() int { return q.Waiting + q.Held }

// Current is a job that waits or runs.
type Current struct {
	Name       string        `json:"name,omitempty"`     // empty if GitHub has not said it yet
	Workflow   string        `json:"workflow,omitempty"` // its name; empty like that of the job
	Repository string        `json:"repository"`
	Profile    string        `json:"profile"`
	Runner     string        `json:"runner,omitempty"`
	Cloud      string        `json:"cloud,omitempty"` // of the runner
	URL        string        `json:"url,omitempty"`   // of the workflow run
	Trigger    Trigger       `json:"trigger,omitzero"`
	Queued     time.Time     `json:"queued,omitzero"`
	Started    time.Time     `json:"started,omitzero"`   // zero while it waits
	Waited     time.Duration `json:"-"`                  // until it started; 0 if it is not known
	Cost       float64       `json:"cost_usd,omitempty"` // so far
	// Starting is set while a runner has a job and GitHub has not said which. It is probably this one, so no job is here twice.
	Starting bool `json:"probably_starting,omitempty"`
	// Only of a job elsewhere, which has no profile: where it runs, and the label that it asks for.
	Place   string `json:"place,omitempty"`
	Machine string `json:"machine,omitempty"`
	Free    bool   `json:"free,omitempty"` // it costs nothing, whatever the price
	// Included and Saved are as in Job.
	Included bool    `json:"on_free_minutes,omitempty"`
	Saved    float64 `json:"saved_usd,omitempty"`
}

// Totals count since the start of the controller.
type Totals struct {
	Finished map[string]int `json:"finished"` // by result
	Lost     int            `json:"lost"`     // with their VM
	Repeated int            `json:"repeated"` // because they were lost
	GivenUp  int            `json:"given_up"` // lost more often than max_retries
	Waits    Waits          `json:"-"`
	Runs     Waits          `json:"-"`        // how long the jobs ran
	Cost     float64        `json:"cost_usd"` // of the slots that the jobs had
}

// Finish counts one job.
func (t *Totals) Finish(result string) {
	if t.Finished == nil {
		t.Finished = map[string]int{}
	}
	t.Finished[result]++
}

// WaitLimits are the upper limits of the counts in Waits, in seconds. There is one more count, for everything above.
var WaitLimits = [...]float64{15, 30, 60, 120, 300, 600, 1800, 3600, 14400}

// Waits is a histogram of how long jobs waited for a runner, or ran.
type Waits struct {
	Counts [len(WaitLimits) + 1]int
	Sum    float64 // seconds
}

// Add counts one job.
func (w *Waits) Add(d time.Duration) {
	s := max(0, d.Seconds())
	i := slices.IndexFunc(WaitLimits[:], func(limit float64) bool { return s <= limit })
	if i < 0 {
		i = len(WaitLimits)
	}
	w.Counts[i]++
	w.Sum += s
}

// Profile is one kind of runner.
type Profile struct {
	Name        string        `json:"name"`
	IdleTimeout time.Duration `json:"-"`
	MaxAge      time.Duration `json:"-"`
	WaitForSlot time.Duration `json:"-"`                        // before a new VM that would not be full; policy.Forever: as long as others have jobs
	OneJob      bool          `json:"one_job_per_vm,omitempty"` // a VM goes after its first job
	Variants    []Variant     `json:"variants"`                 // exactly one without a name if the profile has no variants
	Active      string        `json:"active_variant"`
	Default     string        `json:"default_variant,omitempty"`
	Until       time.Time     `json:"active_until,omitzero"` // then the default is active again
	// Problem says why the choice of a person does not count, or that it is not known.
	Problem string `json:"problem,omitempty"`
}

// Variant is one of the ways in which a profile gets its VMs.
type Variant struct {
	Name string `json:"name,omitempty"`
	Sharing
	// ChooseBy is cost or time if the candidates are chosen by that and not by their order in the configuration.
	ChooseBy string  `json:"choose_by,omitempty"`
	MaxPrice float64 `json:"max_price_usd_per_hour,omitempty"`
	Similar  float64 `json:"similar,omitempty"` // the part by which others may be worse than the best one and are drawn too
	// With SoftMaxVMs of this variant, a new one is only for a job that has waited for SoftMaxWait. 0: there is no soft limit.
	SoftMaxVMs  int           `json:"soft_max_vms,omitempty"`
	SoftMaxWait time.Duration `json:"-"`
	Candidates  []Candidate   `json:"candidates"` // in the order in which they are tried
	VMHours     float64       `json:"vm_hours_last_24h"`
}

// Sharing is how the jobs of a VM share it.
type Sharing struct {
	Slots        int   `json:"slots_per_vm"`
	JobMemory    int64 `json:"job_memory_bytes"`
	DockerMemory int64 `json:"docker_memory_bytes,omitempty"` // part of JobMemory; 0: Docker's data is on the disk
}

// Mixed tells whether the VMs of some candidates are shared in another way than the variant says.
func (v Variant) Mixed() bool {
	return slices.ContainsFunc(v.Candidates, func(c Candidate) bool { return c.Own != nil })
}

// Of returns how the jobs share a VM of a candidate.
func (v Variant) Of(c Candidate) Sharing {
	if c.Own != nil {
		return *c.Own
	}
	return v.Sharing
}

// Draws tells whether there is a tier with several candidates, of which one is drawn.
func (v Variant) Draws() bool {
	for i, c := range v.Candidates {
		if i > 0 && !c.TooDear && c.Tier == v.Candidates[i-1].Tier {
			return true
		}
	}
	return false
}

// Forever tells whether jobs wait for a slot without a limit.
func (p Profile) Forever() bool { return p.WaitForSlot == policy.Forever }

// Now returns the active variant.
func (p Profile) Now() Variant {
	for _, v := range p.Variants {
		if v.Name == p.Active {
			return v
		}
	}
	return Variant{}
}

// Candidate is one way to create a VM.
type Candidate struct {
	Machine
	// Tier is its place in the order, from 1 on. For a new VM one of those with the same number is drawn.
	Tier int `json:"tier"`
	// Own is how jobs share its VMs, if that is not as in the variant.
	Own *Sharing `json:"other_than_variant,omitempty"`
	// AloneUntil is when it may be tried again after a failure.
	AloneUntil time.Time `json:"left_alone_until,omitzero"`
	Reason     string    `json:"left_alone_because,omitempty"`
	// Price is in USD for each hour of the VM, with everything that the configuration adds. 0: not known.
	Price      float64   `json:"price_usd_per_hour,omitempty"`
	PriceFrom  time.Time `json:"price_read,omitzero"`  // from the cloud; zero: it is from the configuration
	PriceSince time.Time `json:"price_since,omitzero"` // when the cloud set it, if it says so
	PriceExtra float64   `json:"-"`                    // the part of it that the configuration adds
	JobTime    float64   `json:"job_time,omitempty"`   // how long a job takes, compared with the other candidates
	// Cost is that of a job which takes an hour at a job time of 1, in USD. 0: not known.
	Cost float64 `json:"job_cost_usd,omitempty"`
	// TooDear means that it costs more than MaxPrice, so it is not used. Then it has no Tier.
	TooDear bool `json:"above_max_price,omitempty"`
	// CloudFull and CloudSilent mean that its cloud has as many VMs as it may have, or has not answered since the start. Then it is not used for now.
	CloudFull   bool `json:"cloud_at_its_limit,omitempty"`
	CloudSilent bool `json:"cloud_does_not_answer,omitempty"`
	// Place is like Tier, but among those that can be used now. 0: it is Resting.
	Place int `json:"place_now,omitempty"`
}

// Resting tells whether it is not used for new VMs now.
func (c Candidate) Resting() bool {
	return !c.AloneUntil.IsZero() || c.CloudFull || c.CloudSilent || c.TooDear
}

// Machine says what a VM is made of.
type Machine struct {
	Cloud string `json:"cloud"` // the name of the provider in the configuration, like google
	Type  string `json:"type"`
	Zone  string `json:"zone"`
	Spot  bool   `json:"spot"`
}

func (m Machine) String() string {
	if m.Spot {
		return fmt.Sprintf("%s Spot in %s", m.Type, m.Zone)
	}
	return fmt.Sprintf("%s in %s", m.Type, m.Zone)
}

// VM is one machine that exists or is being created.
type VM struct {
	Name    string `json:"name"`
	Profile string `json:"profile"`
	Variant string `json:"variant,omitempty"`
	Machine
	State     string    `json:"state"`
	Asked     bool      `json:"-"` // the cloud has not said yet that it creates the VM
	Created   time.Time `json:"created"`
	IdleSince time.Time `json:"idle_since,omitzero"` // zero while a job runs
	Slots     int       `json:"slots"`
	// Price in USD for each hour, JobTime, and Choice, which says why this kind of VM was taken, are from when the VM was created. Another
	// controller does not know them any more.
	Price float64 `json:"price_usd_per_hour,omitempty"`
	// PriceNow is the last one that is known.
	PriceNow float64 `json:"price_now_usd_per_hour,omitempty"`
	JobTime  float64 `json:"job_time,omitempty"`
	// Cost is what the VM has cost since it was created, in USD, and Unused the part of that for slots without a job. 0 and nil: not known.
	Cost   float64  `json:"cost_usd,omitempty"`
	Unused *float64 `json:"unused_cost_usd,omitempty"`
	Choice string   `json:"chosen_because,omitempty"`
	// ChosenBy is cost or time, or order if that should have counted but no price was known. It is empty if the variant only has an order.
	ChosenBy string   `json:"chosen_by,omitempty"`
	Runners  []Runner `json:"runners"`
	// Drained says why the VM gets no new job although it is ready.
	Drained string `json:"drained_because,omitempty"`
	// Reason and Since say why and since when the VM is broken or being deleted.
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since,omitzero"`
	// Ordered means that the cloud has the order to delete the VM. It goes from the list when the cloud does not show it any more.
	Ordered bool `json:"deletion_ordered,omitempty"`
}

// Busy counts the runners with a job.
func (v VM) Busy() (n int) {
	for _, r := range v.Runners {
		if r.Busy {
			n++
		}
	}
	return n
}

// The states of a VM.
const (
	Starting = "starting"
	Ready    = "ready"
	Broken   = "broken" // gets no new runner
	Deleting = "deleting"
)

// States are all of them, in the order in which a VM goes through them.
var States = []string{Starting, Ready, Broken, Deleting}

// Runner is good for one job.
type Runner struct {
	Name       string    `json:"name"`
	Repository string    `json:"repository"`
	Started    time.Time `json:"started"`
	Busy       bool      `json:"busy"`
	Job        string    `json:"job,omitempty"`      // unknown for a job that began before the controller
	Workflow   string    `json:"workflow,omitempty"` // its name; it may be known later than the job
	URL        string    `json:"url,omitempty"`      // of the workflow run
}

// Reason is the most important of Obstacles in a few words, or nothing.
func (f Fleet) Reason() string {
	if f.WaitsFor != "" {
		return "This controller waits until GitHub lets it take over"
	}
	if !f.Active {
		return "This controller decides nothing now"
	}
	var all []string
	silent := map[string]bool{}
	unknown := 0
	for _, c := range f.Clouds {
		if c.Problem != "" {
			silent[c.Name] = c.Answered.IsZero()
			unknown += c.Unknown
		}
	}
	for _, p := range f.Profiles {
		name := p.Name + ": "
		if len(f.Profiles) == 1 {
			name = ""
		}
		waiting, forSlot, soft, closed := 0, 0, 0, false
		for _, q := range f.Queues {
			if q.Profile != p.Name {
				continue
			}
			if q.Paused || !q.Listening {
				closed = true
				continue
			}
			waiting, forSlot, soft = waiting+q.AllWaiting(), forSlot+q.ForSlot, soft+q.AtSoftLimit
		}
		if waiting == 0 {
			if closed {
				all = append(all, name+"not every repository has a session with GitHub")
			}
			continue
		}
		starting, free := 0, 0
		for _, v := range f.VMs {
			switch {
			case v.Profile != p.Name:
			case v.State == Starting:
				starting++
			case v.State == Ready && v.Drained == "":
				free += max(0, v.Slots-len(v.Runners))
			}
		}
		left := slices.ContainsFunc(p.Now().Candidates, func(c Candidate) bool { return !c.TooDear && !silent[c.Cloud] && !c.AloneUntil.After(f.Now) })
		why := "for a VM"
		switch {
		case free > 0:
			why = "a runner starts"
		case starting > 0:
			why = "a VM starts"
			if starting > 1 {
				why = fmt.Sprintf("%d VMs start", starting)
			}
		case f.VMHours+f.AssumedHours >= f.MaxVMHours:
			why = "the VM hours of the day are used up"
		case len(f.VMs)+unknown >= f.MaxVMs:
			why = fmt.Sprintf("the limit of %d VMs is reached", f.MaxVMs)
		case soft > 0:
			why = fmt.Sprintf("soft limit of %d VMs, a new one after %s", p.Now().SoftMaxVMs, short(p.Now().SoftMaxWait))
		case forSlot > 0:
			why = "for a slot of the others"
		case !left:
			why = "no kind of VM is left to try"
		}
		jobs := "job waits"
		if waiting > 1 {
			jobs = "jobs wait"
		}
		all = append(all, fmt.Sprintf("%s%d %s, %s", name, waiting, jobs, why))
	}
	if len(all) == 0 {
		for name := range silent {
			all = append(all, name+" does not answer")
		}
		slices.Sort(all)
	}
	return strings.Join(all, " · ")
}

func short(d time.Duration) string {
	return strings.NewReplacer("h0m0s", "h", "m0s", "m").Replace(d.String())
}

// Obstacles says what keeps jobs waiting now, in words for people. It is empty if no job waits.
func (f Fleet) Obstacles() []string {
	var all []string
	say := func(format string, args ...any) { all = append(all, fmt.Sprintf(format, args...)) }
	if f.WaitsFor != "" { // it knows nothing else yet
		say("This controller waits until GitHub lets it take over: there is still another session for %s. It is of another controller, or of one that has ended and that GitHub "+
			"has not forgotten yet. Jobs wait at GitHub, and VMs go on with theirs.", f.WaitsFor)
		return all
	}
	waiting, forSlot, soft := map[string]int{}, map[string]int{}, map[string]int{} // by profile
	for _, q := range f.Queues {
		switch {
		case q.Paused:
			say("%s is public, so nothing starts for it.", q.Repository)
		case !q.Listening:
			say("There is no session with GitHub for %s (%s).", q.Repository, q.Profile)
		default:
			waiting[q.Profile] += q.AllWaiting()
			forSlot[q.Profile] += q.ForSlot
			soft[q.Profile] += q.AtSoftLimit
		}
	}
	if !f.Active {
		say("This controller decides nothing now: it has just started, another one works, or GitHub or the cloud does not answer.")
	}
	silent := map[string]bool{} // since the start
	unknown := 0
	for _, c := range f.Clouds {
		if c.Problem != "" {
			silent[c.Name] = c.Answered.IsZero()
			unknown += c.Unknown
			say("%s does not answer: %s. %s", c.Name, c.Problem, c.Effect)
		}
	}
	limited := false
	for _, p := range f.Profiles {
		if waiting[p.Name] == 0 {
			continue
		}
		limited = true
		free, starting := 0, 0
		for _, v := range f.VMs {
			if v.Profile != p.Name {
				continue
			}
			switch v.State {
			case Starting:
				starting++
			case Ready:
				if v.Drained == "" {
					free += max(0, v.Slots-len(v.Runners))
				}
			}
		}
		say("%s: jobs waiting: %d, free slots: %d, VMs starting: %d.", p.Name, waiting[p.Name], free, starting)
		if n := forSlot[p.Name]; n > 0 {
			longest := "however long that takes"
			if !p.Forever() {
				longest = "for " + p.WaitForSlot.String() + " at most"
			}
			say("%s: %d of them would not fill a new VM, so they wait for a slot of the others, %s.", p.Name, n, longest)
		}
		if n := soft[p.Name]; n > 0 {
			say("%s: %d of them wait for a slot because soft_max_vms is %d. One that has waited for %s may get a new VM.", p.Name, n, p.Now().SoftMaxVMs, p.Now().SoftMaxWait)
		}
		alone, dear := 0, 0
		candidates := p.Now().Candidates
		for _, c := range candidates {
			if c.TooDear {
				dear++
				continue
			}
			if silent[c.Cloud] {
				alone++
				continue
			}
			if c.AloneUntil.After(f.Now) {
				alone++
				say("%s: %s is not tried again for %.0f min: %s", p.Name, c.Machine, math.Ceil(c.AloneUntil.Sub(f.Now).Minutes()), c.Reason)
			}
		}
		if dear > 0 && alone+dear == len(candidates) {
			say("%s: %d kinds of VMs cost more than max_price, which is %g USD an hour.", p.Name, dear, p.Now().MaxPrice)
		}
		if alone+dear == len(candidates) {
			say("%s: no other kind of VM is left to try.", p.Name)
		}
	}
	switch n := len(f.VMs); {
	case !limited || n+unknown < f.MaxVMs:
	case unknown > 0:
		say("There are %d VMs, %d more are counted that nobody knows, and max_vms is %d.", n, unknown, f.MaxVMs)
	default:
		say("There are %d VMs, and max_vms is %d.", n, f.MaxVMs)
	}
	for _, c := range f.Clouds {
		n := 0
		for _, v := range f.VMs {
			if v.Cloud == c.Name {
				n++
			}
		}
		if limited && c.MaxVMs > 0 && n >= c.MaxVMs {
			say("There are %d VMs in %s, and provider.%s.max_vms is %d.", n, c.Name, c.Name, c.MaxVMs)
		}
	}
	switch {
	case f.VMHours+f.AssumedHours < f.MaxVMHours:
	case f.AssumedHours > 0:
		say("%s %.1f VM hours were used in the last 24 hours, %.1f more are assumed, and max_vm_hours_per_day is %g. No new VM is created.",
			f.HoursProblem, f.VMHours, f.AssumedHours, f.MaxVMHours)
	default:
		say("%.1f VM hours were used in the last 24 hours, and max_vm_hours_per_day is %g. No new VM is created.", f.VMHours, f.MaxVMHours)
	}
	return all
}
