package pretend

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/actions/scaleset"
	"github.com/google/uuid"
)

const (
	withdrawAfter = 5 * time.Minute                // an assigned job without a runner
	withdrawals   = 2                              // as many were seen; the third assignment stayed
	lostAfter     = 9*time.Minute + 30*time.Second // until GitHub notices that a runner is gone
	pollTime      = 50 * time.Second
	sessionTime   = 2 * time.Minute // a guess: how long a session without a poll stays
)

// GitHub pretends to be the REST API, the scale set service and the place where runners fetch their jobs. The App is installed for
// example/app, example/api and example/web.
type GitHub struct {
	URL  string   // where it is served
	Mute bool     // no news about jobs any more, as if messages got lost
	Left int      // how many calls are left until the next hour; 0: nothing is said about it
	More []string // repositories that the App can only read
	Asks int      // how many questions about workflow runs GitHub has counted

	state
	public  map[string]bool // repositories
	last    int64
	runs    []*WorkflowRun // the id is the place, from 1
	sets    map[int64]*set
	runners map[int64]*ghRunner
	jobs    []*Job
}

type set struct {
	id       int64
	repo     string
	name     string
	created  time.Time
	session  string
	polled   time.Time
	capacity int
	inbox    []map[string]any
	sent     int  // messages of the inbox that are in the last answer
	urgent   bool // a message that ends the long poll
	message  int
}

type ghRunner struct {
	id   int64
	name string
	set  *set
	job  *Job
	used bool

	label   string // of one without a scale set, which answers questions
	session bool
}

// Job is one job of a workflow.
type Job struct {
	Repo     string
	Name     string
	Label    string
	Duration time.Duration
	Queued   time.Time
	Status   string // queued, assigned, running, completed
	Result   string
	Started  time.Time
	Runner   string

	Fails    bool              // it ends with a failure of its own
	ID       int64             // another one in each attempt
	Attempts int               // how often it was started
	Group    string            // of its runner
	Inputs   map[string]string // of the reusable workflow that it is in
	Outputs  map[string]string
	Note     string

	run      *WorkflowRun
	ended    time.Time
	assigned time.Time
	tries    int
	over     chan struct{} // closed when it is completed
}

// WorkflowRun has jobs that begin together.
type WorkflowRun struct {
	Jobs     []*Job // as they are in the current attempt
	FailFast bool   // the first failure cancels the others

	Event, Branch string // what it is for; empty: GitHub does not say it
	PR            int    // open, and with the commit of the run
	StalePR       int    // open too, and another one of the same branch
	Jobless       string // the status while GitHub has not made the jobs of the current attempt; Make ends it

	id        int64
	repo      string
	created   time.Time
	began     time.Time // the current attempt
	cancelled bool
	before    [][]Job // the earlier attempts
}

// in tells whether the job waits in a scale set.
func (j *Job) in(s *set) bool { return j.Repo == s.repo && j.Label == s.name }

// shown is the state in the REST API.
func (j *Job) shown() string {
	switch j.Status {
	case "running":
		return "in_progress"
	case "completed":
		return "completed"
	}
	return "queued"
}

// NewGitHub returns one without scale sets and jobs. It must get its URL before the first request.
func NewGitHub() *GitHub {
	return &GitHub{public: map[string]bool{}, last: 100, sets: map[int64]*set{}, runners: map[int64]*ghRunner{}}
}

func (g *GitHub) id() int64 { g.last++; return g.last }

// SetPublic lets everybody see a repository, or not any more.
func (g *GitHub) SetPublic(repo string, public bool) {
	g.Lock()
	defer g.Unlock()
	g.public[repo] = public
}

// Queue adds a job of example/app that waits for a runner with the label.
func (g *GitHub) Queue(name, label string, duration time.Duration) *Job {
	return g.QueueIn("example/app", name, label, duration)
}

// QueueIn adds a job of any repository.
func (g *GitHub) QueueIn(repo, name, label string, duration time.Duration) *Job {
	j := &Job{Name: name, Label: label, Duration: duration}
	g.Start(repo, &WorkflowRun{Jobs: []*Job{j}})
	return j
}

// Start begins a workflow run. Its jobs need a name, a label and a duration.
func (g *GitHub) Start(repo string, r *WorkflowRun) {
	g.Lock()
	defer g.Unlock()
	g.runs = append(g.runs, r)
	r.id, r.repo, r.created, r.began = int64(len(g.runs)), repo, time.Now(), time.Now()
	g.add(r)
}

// Make gives a run its jobs that had none.
func (g *GitHub) Make(r *WorkflowRun, jobs ...*Job) {
	g.Lock()
	defer g.Unlock()
	r.Jobless, r.Jobs = "", jobs
	g.add(r)
}

func (g *GitHub) add(r *WorkflowRun) {
	for _, j := range r.Jobs {
		j.Repo, j.run = r.repo, r
		g.enqueue(j)
		g.jobs = append(g.jobs, j)
	}
	g.change()
}

func (g *GitHub) enqueue(j *Job) {
	j.ID, j.Queued, j.Status, j.over = g.id(), time.Now(), "queued", make(chan struct{})
	j.Result, j.Runner, j.Started, j.ended, j.assigned, j.tries = "", "", time.Time{}, time.Time{}, time.Time{}, 0
	j.Attempts++
}

// Cancel ends the workflow run of a job, as a person would do it.
func (g *GitHub) Cancel(j *Job) {
	g.Lock()
	defer g.Unlock()
	j.run.cancelled = true
	for _, j := range j.run.Jobs {
		g.complete(j, "canceled")
	}
}

func (r *WorkflowRun) done() bool {
	return r.Jobless == "" && !slices.ContainsFunc(r.Jobs, func(j *Job) bool { return j.Status != "completed" })
}

func (r *WorkflowRun) status() string {
	switch {
	case r.Jobless != "":
		return r.Jobless
	case r.done():
		return "completed"
	case !slices.ContainsFunc(r.Jobs, func(j *Job) bool { return j.shown() != "queued" }):
		return "queued"
	}
	return "in_progress"
}

// updated is when something of it changed last.
func (r *WorkflowRun) updated() time.Time {
	last := r.created
	for _, j := range r.Jobs {
		for _, t := range []time.Time{j.Queued, j.Started, j.ended} {
			if t.After(last) {
				last = t
			}
		}
	}
	return last
}

// now returns a copy of the jobs of the current attempt.
func (r *WorkflowRun) now() (all []Job) {
	if r.Jobless != "" {
		return nil
	}
	for _, j := range r.Jobs {
		all = append(all, *j)
	}
	return all
}

func (r *WorkflowRun) conclusion() any {
	has := func(result string) bool {
		return slices.ContainsFunc(r.Jobs, func(j *Job) bool { return j.Result == result })
	}
	switch {
	case !r.done():
		return nil
	case r.cancelled:
		return "cancelled"
	case has("failed"):
		return "failure"
	case has("canceled"):
		return "cancelled"
	}
	return "success"
}

// repeat begins the next attempt of a run with some of its jobs.
func (g *GitHub) repeat(r *WorkflowRun, again func(j *Job) bool) (int, any) {
	if !r.done() {
		return 403, map[string]any{"message": "This workflow is already running"}
	}
	if !slices.ContainsFunc(r.Jobs, again) {
		return 403, map[string]any{"message": "This workflow run cannot be retried"}
	}
	r.before, r.cancelled, r.began = append(r.before, r.now()), false, time.Now()
	for _, j := range r.Jobs {
		if again(j) {
			g.enqueue(j)
		} else {
			j.ID = g.id()
		}
	}
	g.change()
	return 201, map[string]any{}
}

// EndSessions forgets who listens to the scale sets of a repository.
func (g *GitHub) EndSessions(repo string) {
	g.Lock()
	defer g.Unlock()
	for _, s := range g.sets {
		if s.repo == repo {
			s.session = ""
		}
	}
	g.change()
}

// Jobs returns a copy of all jobs.
func (g *GitHub) Jobs() []Job {
	g.Lock()
	defer g.Unlock()
	var all []Job
	for _, j := range g.jobs {
		all = append(all, *j)
	}
	return all
}

// Runners returns how many are registered.
func (g *GitHub) Runners() int {
	g.Lock()
	defer g.Unlock()
	return len(g.runners)
}

// Run is what a runner does with its configuration: it waits for a job and works on it. If the context ends before, GitHub notices
// it after minutes, or at once if the cause is ErrPolite.
func (g *GitHub) Run(ctx context.Context, config string, started func()) error {
	g.Lock()
	defer g.Unlock()
	b, _ := base64.StdEncoding.DecodeString(config)
	id, _ := strconv.ParseInt(string(b), 10, 64)
	r := g.runners[id]
	if r == nil || r.used {
		return fmt.Errorf("GitHub knows no runner for this configuration")
	}
	r.used = true
	for r.job == nil {
		i := slices.IndexFunc(g.jobs, func(j *Job) bool { return j.Status == "assigned" && j.in(r.set) })
		if g.runners[id] != nil && i >= 0 {
			r.job = g.jobs[i]
			break
		}
		if !g.wait(ctx, nil) && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	j := r.job
	j.Status, j.Started, j.Runner = "running", time.Now(), r.name
	g.tell(r.set, scaleset.MessageTypeJobStarted, j, false)
	g.change()
	attempt, over := j.ID, j.over
	g.Unlock()
	started()
	end := time.NewTimer(j.Duration)
	defer end.Stop()
	var err error
	select {
	case <-end.C:
	case <-over: // cancelled
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	g.Lock()
	switch {
	case j.ID != attempt || j.Status == "completed":
		return err
	case err == nil && j.Fails:
		g.complete(j, "failed")
	case err == nil:
		g.complete(j, "succeeded")
	case errors.Is(err, ErrPolite):
		g.complete(j, "failed")
	default:
		time.AfterFunc(lostAfter, func() {
			g.Lock()
			defer g.Unlock()
			if j.ID == attempt {
				g.complete(j, "failed")
			}
		})
		return err
	}
	return err
}

// ErrPolite is the cause of a stop that lets the runner say goodbye.
var ErrPolite = errors.New("stopped politely")

func (g *GitHub) complete(j *Job, result string) {
	if j.Status == "completed" {
		return
	}
	seen := j.Status != "queued"
	j.Status, j.Result, j.ended = "completed", result, time.Now()
	close(j.over)
	for id, r := range g.runners {
		if r.job == j {
			delete(g.runners, id)
		}
	}
	for _, s := range g.sets {
		if seen && j.in(s) {
			g.tell(s, scaleset.MessageTypeJobCompleted, j, true)
		}
	}
	if j.run.FailFast && result == "failed" {
		for _, other := range j.run.Jobs {
			g.complete(other, "canceled")
		}
	}
	g.change()
}

func (g *GitHub) tell(s *set, kind scaleset.MessageType, j *Job, urgent bool) {
	if g.Mute {
		return
	}
	owner, repo, _ := strings.Cut(j.Repo, "/")
	ref := "refs/heads/" + j.run.Branch
	if j.run.PR != 0 {
		ref = fmt.Sprintf("refs/pull/%d/merge", j.run.PR)
	}
	s.inbox = append(s.inbox, map[string]any{
		"messageType": kind, "jobDisplayName": j.Name, "result": j.Result, "runnerName": j.Runner,
		"workflowRunId": j.run.id, "scaleSetAssignTime": j.assigned, "runnerAssignTime": j.Started, "finishTime": j.ended,
		"queueTime": time.Time{}, // the real one does not fill it either
		"eventName": j.run.Event, "ownerName": owner, "repositoryName": repo, "jobWorkflowRef": j.Repo + "/.github/workflows/ci.yml@" + ref,
	})
	s.urgent = s.urgent || urgent
}

func (g *GitHub) wanted(s *set) (n int) {
	for _, j := range g.jobs {
		if j.in(s) && (j.Status == "assigned" || j.Status == "running") {
			n++
		}
	}
	return n
}

func (g *GitHub) statistic(s *set) *scaleset.RunnerScaleSetStatistic {
	running := 0
	for _, j := range g.jobs {
		if j.in(s) && j.Status == "running" {
			running++
		}
	}
	return &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: g.wanted(s), TotalRunningJobs: running}
}

// assign gives waiting jobs to a scale set that listens, and withdraws those that no runner took.
func (g *GitHub) assign(s *set) {
	n := g.wanted(s)
	for _, j := range g.jobs {
		if !j.in(s) {
			continue
		}
		switch {
		case j.Status == "assigned" && time.Since(j.assigned) >= withdrawAfter && j.tries <= withdrawals:
			j.Status = "queued"
			n--
			g.tell(s, scaleset.MessageTypeJobCompleted, j, true)
		case j.Status == "queued" && n < s.capacity:
			j.Status, j.assigned = "assigned", time.Now()
			j.tries++
			n++
			g.tell(s, scaleset.MessageTypeJobAssigned, j, true)
			g.change()
		}
	}
}

// Take gives a job to a runner outside the fleet, and End ends it.
func (g *GitHub) Take(j *Job, runner, group string) {
	g.Lock()
	defer g.Unlock()
	j.Status, j.Started, j.Runner, j.Group = "running", time.Now(), runner, group
	g.change()
}

// End ends a job.
func (g *GitHub) End(j *Job, result string) {
	g.Lock()
	defer g.Unlock()
	g.complete(j, result)
}

// untilWithdrawal is how long nothing happens by itself, at most the given time.
func (g *GitHub) untilWithdrawal(s *set, most time.Duration) time.Duration {
	for _, j := range g.jobs {
		if j.in(s) && j.Status == "assigned" && j.tries <= withdrawals {
			most = min(most, max(0, withdrawAfter-time.Since(j.assigned)))
		}
	}
	return most
}

// unchanged tells whether who asks knows the answer already. Such a question does not count.
func (g *GitHub) unchanged(w http.ResponseWriter, r *http.Request, body any) bool {
	b, _ := json.Marshal(body)
	mark := fmt.Sprintf(`"%x"`, sha256.Sum256(b))
	w.Header().Set("ETag", mark)
	same := r.Header.Get("If-None-Match") == mark
	if !same {
		g.Asks++
	}
	if g.Left > 0 {
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(g.Left))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Truncate(time.Hour).Add(time.Hour).Unix(), 10))
	}
	return same
}

// Handler serves the REST API and the scale set service.
func (g *GitHub) Handler() http.Handler {
	mux := http.NewServeMux()
	answer := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			g.Lock()
			status, body := f(r)
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/runs") && g.unchanged(w, r, body) {
				status, body = http.StatusNotModified, nil
			}
			g.Unlock()
			respond(w, status, body)
		})
	}
	const repo = "/api/v3/repos/example/{name}"
	name := func(r *http.Request) string { return "example/" + r.PathValue("name") }
	installed := []string{"example/app", "example/api", "example/web"}
	answer("GET /api/v3/users/{owner}/installation", func(*http.Request) (int, any) { return 404, map[string]any{"message": "Not Found"} })
	answer("GET /api/v3/orgs/{owner}/installation", func(r *http.Request) (int, any) {
		if r.PathValue("owner") != "example" {
			return 404, map[string]any{"message": "Not Found"}
		}
		return 200, map[string]any{"id": 7}
	})
	answer("GET /api/v3/installation/repositories", func(r *http.Request) (int, any) {
		list := []any{}
		for _, one := range page(r, append(slices.Clone(installed), g.More...)) {
			list = append(list, map[string]any{"full_name": one, "archived": strings.HasSuffix(one, "-old"), "disabled": false})
		}
		return 200, map[string]any{"total_count": len(installed) + len(g.More), "repositories": list}
	})
	answer("GET /api/v3/rate_limit", func(*http.Request) (int, any) {
		reset := time.Now().Truncate(time.Hour).Add(time.Hour).Unix()
		return 200, map[string]any{"resources": map[string]any{"core": map[string]any{"limit": 5000, "remaining": g.Left, "reset": reset}}}
	})
	soon := func() time.Time { return time.Now().Add(time.Hour) }
	answer("GET "+repo+"/installation", func(r *http.Request) (int, any) {
		if !slices.Contains(installed, name(r)) {
			return 404, map[string]any{"message": "Not Found"}
		}
		return 200, map[string]any{"id": 7}
	})
	answer("POST /api/v3/app/installations/7/access_tokens", func(*http.Request) (int, any) {
		return 201, map[string]any{"token": "installation", "expires_at": soon()}
	})
	answer("GET "+repo, func(r *http.Request) (int, any) { return 200, map[string]any{"private": !g.public[name(r)]} })
	answer("POST "+repo+"/actions/runners/registration-token", func(*http.Request) (int, any) {
		return 201, map[string]any{"token": "registration", "expires_at": soon()}
	})
	answer("POST /api/v3/actions/runner-registration", func(r *http.Request) (int, any) {
		at, _ := url.Parse(read[struct{ URL string }](r).URL)
		return 200, map[string]any{"url": g.URL + "/service" + at.Path, "token": unsignedToken(soon())}
	})

	run := func(r *http.Request) *WorkflowRun {
		if n := number(r, "run"); n >= 1 && int(n) <= len(g.runs) && g.runs[n-1].repo == name(r) {
			return g.runs[n-1]
		}
		return nil
	}
	missing := map[string]any{"message": "Not Found"}
	describe := func(w *WorkflowRun) map[string]any {
		open := []any{}
		for number, commit := range map[int]string{w.StalePR: "later", w.PR: "this"} {
			if number != 0 {
				open = append(open, map[string]any{"number": number, "head": map[string]any{"ref": w.Branch, "sha": commit}})
			}
		}
		return map[string]any{"event": w.Event, "head_branch": w.Branch, "head_sha": "this", "pull_requests": open,
			"id": w.id, "status": w.status(), "conclusion": w.conclusion(), "run_attempt": len(w.before) + 1, "name": "CI", "created_at": w.created, "run_started_at": w.began, "updated_at": w.updated(), "repository": map[string]any{"private": !g.public[w.repo]}}
	}
	answer("GET "+repo+"/actions/runs", func(r *http.Request) (int, any) {
		since, _ := time.Parse(time.RFC3339, strings.TrimPrefix(r.FormValue("created"), ">="))
		status := r.FormValue("status")
		var runs []*WorkflowRun
		for _, w := range slices.Backward(g.runs) {
			if w.repo == name(r) && !w.created.Before(since) && (status == "" || status == w.status()) {
				runs = append(runs, w)
			}
		}
		list := []any{}
		for _, w := range page(r, runs) {
			list = append(list, describe(w))
		}
		return 200, map[string]any{"total_count": len(runs), "workflow_runs": list}
	})
	answer("GET "+repo+"/actions/runs/{run}", func(r *http.Request) (int, any) {
		w := run(r)
		if w == nil {
			return 404, missing
		}
		return 200, describe(w)
	})
	type numbered struct {
		Job
		attempt int
	}
	attempts := func(w *WorkflowRun) (all []numbered) {
		for i, a := range append(slices.Clone(w.before), w.now()) {
			for _, j := range a {
				all = append(all, numbered{j, i + 1})
			}
		}
		return all
	}
	jobs := func(r *http.Request, w *WorkflowRun, wanted func(attempt int) bool) (int, any) {
		all := slices.DeleteFunc(attempts(w), func(j numbered) bool { return !wanted(j.attempt) })
		list := []any{}
		for _, j := range page(r, all) {
			result := map[string]any{"succeeded": "success", "failed": "failure", "canceled": "cancelled"}[j.Result]
			var began, ended any
			if !j.Started.IsZero() {
				began = j.Started
			}
			if !j.ended.IsZero() {
				ended = j.ended
			}
			list = append(list, map[string]any{
				"id": j.ID, "name": j.Name, "status": j.shown(), "conclusion": result, "runner_name": j.Runner,
				"labels": []string{j.Label}, "created_at": j.Queued, "started_at": began, "completed_at": ended, "run_id": w.id, "run_attempt": j.attempt,
				"workflow_name": "CI", "runner_group_name": j.Group, "head_branch": w.Branch,
			})
		}
		return 200, map[string]any{"total_count": len(all), "jobs": list}
	}
	answer("GET "+repo+"/actions/runs/{run}/jobs", func(r *http.Request) (int, any) {
		if w := run(r); w != nil {
			return jobs(r, w, func(n int) bool { return n == len(w.before)+1 || r.FormValue("filter") == "all" })
		}
		return 404, missing
	})
	answer("GET "+repo+"/actions/runs/{run}/attempts/{attempt}/jobs", func(r *http.Request) (int, any) {
		w, n := run(r), int(number(r, "attempt"))
		if w == nil || n < 1 || n > len(w.before)+1 {
			return 404, missing
		}
		return jobs(r, w, func(attempt int) bool { return attempt == n })
	})
	answer("POST "+repo+"/actions/runs/{run}/rerun-failed-jobs", func(r *http.Request) (int, any) {
		w := run(r)
		if w == nil {
			return 404, missing
		}
		return g.repeat(w, func(j *Job) bool { return j.Result == "failed" || j.Result == "canceled" })
	})
	answer("POST "+repo+"/actions/jobs/{job}/rerun", func(r *http.Request) (int, any) {
		id := number(r, "job")
		for _, w := range g.runs {
			if w.repo == name(r) && slices.ContainsFunc(w.Jobs, func(j *Job) bool { return j.ID == id }) {
				return g.repeat(w, func(j *Job) bool { return j.ID == id })
			}
		}
		return 404, missing
	})

	const service = "/service/example/{name}/_apis"
	const sets = service + "/runtime/runnerscalesets"
	answer("GET "+sets, func(r *http.Request) (int, any) {
		list := []any{}
		for _, s := range g.sets {
			if s.repo == name(r) {
				list = append(list, map[string]any{"id": s.id, "name": s.name, "createdOn": s.created})
			}
		}
		return 200, map[string]any{"count": len(list), "value": list}
	})
	answer("POST "+sets, func(r *http.Request) (int, any) {
		s := &set{id: g.id(), repo: name(r), name: read[scaleset.RunnerScaleSet](r).Name, created: time.Now()}
		for _, old := range g.sets {
			if old.repo == s.repo && old.name == s.name {
				return 409, map[string]any{"typeName": "RunnerScaleSetExistsException", "message": "the name is taken"}
			}
		}
		g.sets[s.id] = s
		return 200, map[string]any{"id": s.id, "name": s.name, "createdOn": s.created}
	})
	answer("POST "+sets+"/{set}/sessions", func(r *http.Request) (int, any) {
		s := g.sets[number(r, "set")]
		if s.session != "" && time.Since(s.polled) < sessionTime {
			return 409, map[string]any{"typeName": "TaskAgentSessionConflictException", "message": "there is a session"}
		}
		id := uuid.New()
		s.session, s.polled = id.String(), time.Now()
		return 200, g.session(s, id)
	})
	answer("PATCH "+sets+"/{set}/sessions/{session}", func(r *http.Request) (int, any) {
		s := g.sets[number(r, "set")]
		if s.session != r.PathValue("session") {
			return 404, map[string]any{"message": "no such session"}
		}
		return 200, g.session(s, uuid.MustParse(s.session))
	})
	answer("DELETE "+sets+"/{set}/sessions/{session}", func(r *http.Request) (int, any) {
		if s := g.sets[number(r, "set")]; s.session == r.PathValue("session") {
			s.session = ""
		}
		return 204, nil
	})
	answer("POST "+sets+"/{set}/generatejitconfig", func(r *http.Request) (int, any) {
		n := &ghRunner{id: g.id(), name: read[scaleset.RunnerScaleSetJitRunnerSetting](r).Name, set: g.sets[number(r, "set")]}
		for _, old := range g.runners {
			if old.name == n.name {
				return 409, map[string]any{"typeName": "AgentExistsException", "message": "the name is taken"}
			}
		}
		g.runners[n.id] = n
		return 200, map[string]any{
			"encodedJITConfig": base64.StdEncoding.EncodeToString([]byte(strconv.FormatInt(n.id, 10))),
			"runner":           map[string]any{"id": n.id, "name": n.name},
		}
	})
	answer("DELETE "+service+"/distributedtask/pools/0/agents/{runner}", func(r *http.Request) (int, any) {
		n := g.runners[number(r, "runner")]
		switch {
		case n == nil:
			return 404, map[string]any{"typeName": "AgentNotFoundException", "message": "no such runner"}
		case n.job != nil:
			return 400, map[string]any{"typeName": "JobStillRunningException", "message": "the runner is running a job"}
		}
		delete(g.runners, n.id)
		return 204, nil
	})
	mux.HandleFunc("GET /queue/{set}/{session}", g.poll)
	g.answers(mux, answer)
	answer("DELETE /queue/{set}/{session}/{message}", func(r *http.Request) (int, any) {
		if s := g.sets[number(r, "set")]; int(number(r, "message")) == s.message {
			s.inbox, s.sent = s.inbox[s.sent:], 0
			s.urgent = len(s.inbox) > 0
		}
		return 204, nil
	})
	return mux
}

func (g *GitHub) session(s *set, id uuid.UUID) scaleset.RunnerScaleSetSession {
	return scaleset.RunnerScaleSetSession{
		SessionID:               id,
		MessageQueueURL:         fmt.Sprintf("%s/queue/%d/%s", g.URL, s.id, id),
		MessageQueueAccessToken: "queue",
		Statistics:              g.statistic(s),
	}
}

func (g *GitHub) poll(w http.ResponseWriter, r *http.Request) {
	end := time.Now().Add(pollTime)
	g.Lock()
	defer g.Unlock()
	s := g.sets[number(r, "set")]
	for over := false; ; {
		if s.session != r.PathValue("session") {
			respond(w, http.StatusUnauthorized, nil)
			return
		}
		s.polled = time.Now()
		s.capacity, _ = strconv.Atoi(r.Header.Get(scaleset.HeaderScaleSetMaxCapacity))
		g.assign(s)
		if s.urgent || over && len(s.inbox) > 0 {
			s.message++
			s.sent = len(s.inbox)
			body, _ := json.Marshal(s.inbox)
			respond(w, 200, map[string]any{
				"messageId": s.message, "messageType": "RunnerScaleSetJobMessages", "body": string(body),
				"statistics": g.statistic(s),
			})
			return
		}
		if over {
			respond(w, http.StatusAccepted, nil)
			return
		}
		next := time.NewTimer(g.untilWithdrawal(s, time.Until(end)))
		g.wait(r.Context(), next.C)
		next.Stop()
		if r.Context().Err() != nil {
			return
		}
		over = time.Until(end) <= 0
	}
}

// page returns the part of a list that a request asks for.
func page[T any](r *http.Request, all []T) []T {
	size, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	from := min((n-1)*size, len(all))
	return all[from:min(from+size, len(all))]
}

func number(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n
}

// unsignedToken has only what the client reads: the time when it ends.
func unsignedToken(until time.Time) string {
	part := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return part(map[string]any{"alg": "none", "typ": "JWT"}) + "." + part(map[string]any{"exp": until.Unix()}) + "."
}
