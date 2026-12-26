package pretend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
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

// GitHub pretends to be the REST API, the scale set service and the place where runners fetch their jobs. It has one repository,
// example/app.
type GitHub struct {
	URL     string // where it is served
	Private bool
	Mute    bool // no news about jobs any more, as if messages got lost

	state
	last    int64
	sets    map[int64]*set
	runners map[int64]*ghRunner
	jobs    []*Job
}

type set struct {
	id       int64
	name     string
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
}

// Job is one job of a workflow.
type Job struct {
	Name     string
	Label    string
	Duration time.Duration
	Queued   time.Time
	Status   string // queued, assigned, running, completed
	Result   string
	Started  time.Time
	Runner   string

	assigned time.Time
	tries    int
}

// NewGitHub returns one without scale sets and jobs. It must get its URL before the first request.
func NewGitHub() *GitHub {
	return &GitHub{Private: true, last: 100, sets: map[int64]*set{}, runners: map[int64]*ghRunner{}}
}

func (g *GitHub) id() int64 { g.last++; return g.last }

// Queue adds a job that waits for a runner with the label.
func (g *GitHub) Queue(name, label string, duration time.Duration) *Job {
	g.Lock()
	defer g.Unlock()
	j := &Job{Name: name, Label: label, Duration: duration, Queued: time.Now(), Status: "queued"}
	g.jobs = append(g.jobs, j)
	g.change()
	return j
}

// Cancel ends a job, as a person would do it.
func (g *GitHub) Cancel(j *Job) {
	g.Lock()
	defer g.Unlock()
	g.complete(j, "canceled")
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
		i := slices.IndexFunc(g.jobs, func(j *Job) bool { return j.Status == "assigned" && j.Label == r.set.name })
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
	g.Unlock()
	started()
	end := time.NewTimer(j.Duration)
	defer end.Stop()
	var err error
	select {
	case <-end.C:
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	g.Lock()
	switch {
	case err == nil:
		g.complete(j, "succeeded")
	case errors.Is(err, ErrPolite):
		g.complete(j, "failed")
	default:
		time.AfterFunc(lostAfter, func() {
			g.Lock()
			defer g.Unlock()
			g.complete(j, "failed")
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
	j.Status, j.Result = "completed", result
	for id, r := range g.runners {
		if r.job == j {
			delete(g.runners, id)
		}
	}
	for _, s := range g.sets {
		if seen && s.name == j.Label {
			g.tell(s, scaleset.MessageTypeJobCompleted, j, true)
		}
	}
	g.change()
}

func (g *GitHub) tell(s *set, kind scaleset.MessageType, j *Job, urgent bool) {
	if g.Mute {
		return
	}
	s.inbox = append(s.inbox, map[string]any{
		"messageType": kind, "jobDisplayName": j.Name, "result": j.Result, "runnerName": j.Runner,
		"workflowRunId": 1, "queueTime": j.Queued, "runnerAssignTime": j.Started,
	})
	s.urgent = s.urgent || urgent
}

func (g *GitHub) wanted(s *set) (n int) {
	for _, j := range g.jobs {
		if j.Label == s.name && (j.Status == "assigned" || j.Status == "running") {
			n++
		}
	}
	return n
}

// assign gives waiting jobs to a scale set that listens, and withdraws those that no runner took.
func (g *GitHub) assign(s *set) {
	n := g.wanted(s)
	for _, j := range g.jobs {
		if j.Label != s.name {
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

// Handler serves the REST API and the scale set service.
func (g *GitHub) Handler() http.Handler {
	mux := http.NewServeMux()
	answer := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			g.Lock()
			status, body := f(r)
			g.Unlock()
			respond(w, status, body)
		})
	}
	const repo = "/api/v3/repos/example/app"
	soon := func() time.Time { return time.Now().Add(time.Hour) }
	answer("GET "+repo+"/installation", func(*http.Request) (int, any) { return 200, map[string]any{"id": 7} })
	answer("GET /api/v3/repos/{owner}/{name}/installation", func(*http.Request) (int, any) {
		return 404, map[string]any{"message": "Not Found"}
	})
	answer("POST /api/v3/app/installations/7/access_tokens", func(*http.Request) (int, any) {
		return 201, map[string]any{"token": "installation", "expires_at": soon()}
	})
	answer("GET "+repo, func(*http.Request) (int, any) { return 200, map[string]any{"private": g.Private} })
	answer("POST "+repo+"/actions/runners/registration-token", func(*http.Request) (int, any) {
		return 201, map[string]any{"token": "registration", "expires_at": soon()}
	})
	answer("POST /api/v3/actions/runner-registration", func(*http.Request) (int, any) {
		return 200, map[string]any{"url": g.URL, "token": unsignedToken(soon())}
	})

	const sets = "/_apis/runtime/runnerscalesets"
	answer("GET "+sets, func(*http.Request) (int, any) {
		list := []any{}
		for _, s := range g.sets {
			list = append(list, map[string]any{"id": s.id, "name": s.name})
		}
		return 200, map[string]any{"count": len(list), "value": list}
	})
	answer("POST "+sets, func(r *http.Request) (int, any) {
		s := &set{id: g.id(), name: read[scaleset.RunnerScaleSet](r).Name}
		g.sets[s.id] = s
		return 200, map[string]any{"id": s.id, "name": s.name}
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
	answer("DELETE /_apis/distributedtask/pools/0/agents/{runner}", func(r *http.Request) (int, any) {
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
		Statistics:              &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: g.wanted(s)},
	}
}

func (g *GitHub) poll(w http.ResponseWriter, r *http.Request) {
	limit := time.After(pollTime)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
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
				"statistics": scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: g.wanted(s)},
			})
			return
		}
		if over {
			respond(w, http.StatusAccepted, nil)
			return
		}
		g.wait(r.Context(), tick.C) // every second, for the withdrawals
		select {
		case <-r.Context().Done():
			return
		case <-limit:
			over = true
		default:
		}
	}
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
