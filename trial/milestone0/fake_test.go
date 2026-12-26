package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// fakeGitHub pretends to be the REST API, the scale set service and the place where runners fetch jobs.
type fakeGitHub struct {
	t   *testing.T
	url string

	mu      sync.Mutex
	next    int64
	private bool
	sets    map[int]*fakeSet
	runs    map[int64]*fakeRun
}

type fakeSet struct {
	id       int
	name     string
	capacity int
	queue    []map[string]any // messages that nobody has acknowledged
	runners  map[string]bool
	message  int
}

type fakeRun struct {
	label   string
	attempt int
	jobs    []*fakeJob
}

type fakeJob struct {
	id         int64
	name       string
	needs      string
	script     string
	status     string // queued, assigned, in_progress, completed
	conclusion string
	runner     string
	attempt    int
	started    time.Time
	since      time.Time // assigned
	tries      int
}

const (
	fakeWithdraw = 700 * time.Millisecond // how long an assigned job waits for a runner
	fakeNotice   = 300 * time.Millisecond // how long a lost runner stays unnoticed
)

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{t: t, next: 100, private: true, sets: map[int]*fakeSet{}, runs: map[int64]*fakeRun{}}
	mux := http.NewServeMux()
	repo := "/api/v3/repos/example/app"
	answer := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			status, body := f(r)
			g.mu.Unlock()
			w.WriteHeader(status)
			if body != nil {
				_ = json.NewEncoder(w).Encode(body)
			}
		})
	}
	expiry := time.Now().Add(time.Hour)
	answer("POST /api/v3/app/installations/7/access_tokens", func(*http.Request) (int, any) {
		return 201, map[string]any{"token": "installation", "expires_at": expiry}
	})
	answer("GET "+repo, func(*http.Request) (int, any) { return 200, map[string]any{"private": g.private} })
	answer("POST "+repo+"/actions/runners/registration-token", func(*http.Request) (int, any) {
		return 201, map[string]any{"token": "registration", "expires_at": expiry}
	})
	answer("POST /api/v3/actions/runner-registration", func(*http.Request) (int, any) {
		token, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(expiry)}).SignedString([]byte("x"))
		return 200, map[string]any{"url": g.url, "token": token}
	})
	answer("GET "+repo+"/actions/runners", func(*http.Request) (int, any) { return 200, map[string]any{"runners": []any{}} })
	answer("POST "+repo+"/actions/workflows/{file}/dispatches", g.dispatch)
	answer("GET "+repo+"/actions/runs/{run}", func(r *http.Request) (int, any) {
		run := g.runs[number(r, "run")]
		status := "queued"
		if run.done() {
			status = "completed"
		}
		return 200, map[string]any{"status": status, "conclusion": run.conclusion(), "run_attempt": run.attempt}
	})
	answer("GET "+repo+"/actions/runs/{run}/jobs", func(r *http.Request) (int, any) {
		var jobs []any
		for _, j := range g.runs[number(r, "run")].jobs {
			status := j.status
			if status == "assigned" {
				status = "queued"
			}
			jobs = append(jobs, map[string]any{
				"id": j.id, "name": j.name, "status": status, "conclusion": j.conclusion,
				"runner_name": j.runner, "run_attempt": j.attempt, "started_at": j.started,
			})
		}
		return 200, map[string]any{"jobs": jobs}
	})
	answer("POST "+repo+"/actions/runs/{run}/cancel", func(r *http.Request) (int, any) {
		for _, j := range g.runs[number(r, "run")].jobs {
			if j.status != "completed" {
				g.complete(g.runs[number(r, "run")], j, "cancelled")
			}
		}
		return 202, nil
	})
	answer("POST "+repo+"/actions/jobs/{job}/rerun", g.rerun)

	sets := "/_apis/runtime/runnerscalesets"
	answer("GET "+sets, func(*http.Request) (int, any) {
		list := []any{}
		for _, s := range g.sets {
			list = append(list, scaleset.RunnerScaleSet{ID: s.id, Name: s.name})
		}
		return 200, map[string]any{"count": len(list), "value": list}
	})
	answer("POST "+sets, func(r *http.Request) (int, any) {
		var s scaleset.RunnerScaleSet
		_ = json.NewDecoder(r.Body).Decode(&s)
		s.ID = int(g.id())
		g.sets[s.ID] = &fakeSet{id: s.ID, name: s.Name, runners: map[string]bool{}}
		return 200, s
	})
	answer("DELETE "+sets+"/{set}", func(r *http.Request) (int, any) {
		delete(g.sets, int(number(r, "set")))
		return 204, nil
	})
	answer("POST "+sets+"/{set}/sessions", func(r *http.Request) (int, any) {
		return 200, scaleset.RunnerScaleSetSession{
			SessionID: uuid.New(), MessageQueueURL: fmt.Sprintf("%s/queue/%s", g.url, r.PathValue("set")),
			MessageQueueAccessToken: "queue", Statistics: &scaleset.RunnerScaleSetStatistic{},
		}
	})
	answer("DELETE "+sets+"/{set}/sessions/{session}", func(*http.Request) (int, any) { return 204, nil })
	answer("POST "+sets+"/{set}/generatejitconfig", func(r *http.Request) (int, any) {
		var setting scaleset.RunnerScaleSetJitRunnerSetting
		_ = json.NewDecoder(r.Body).Decode(&setting)
		g.sets[int(number(r, "set"))].runners[setting.Name] = true
		return 200, map[string]any{"encodedJITConfig": setting.Name, "runner": map[string]any{"id": g.id()}}
	})
	answer("DELETE /_apis/distributedtask/pools/0/agents/{runner}", func(*http.Request) (int, any) { return 204, nil })
	answer("DELETE "+repo+"/actions/runners/{runner}", func(*http.Request) (int, any) {
		return 422, map[string]any{"message": "Runner is currently running a job and cannot be deleted."}
	})
	mux.HandleFunc("GET /queue/{set}", g.poll)
	answer("DELETE /queue/{set}/{message}", func(r *http.Request) (int, any) {
		if s := g.sets[int(number(r, "set"))]; s != nil && len(s.queue) > 0 {
			s.queue = s.queue[1:]
		}
		return 204, nil
	})
	mux.HandleFunc("GET /runner/{name}", g.work)
	answer("POST /runner/{name}/{result}", func(r *http.Request) (int, any) {
		if run, j := g.jobOf(r.PathValue("name")); j != nil {
			g.complete(run, j, r.PathValue("result"))
		}
		return 204, nil
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func number(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n
}

func (g *fakeGitHub) id() int64 { g.next++; return g.next }

func (r *fakeRun) done() bool {
	return !slices.ContainsFunc(r.jobs, func(j *fakeJob) bool { return j.status != "completed" })
}

func (r *fakeRun) conclusion() string {
	for _, c := range []string{"failure", "cancelled"} {
		if slices.ContainsFunc(r.jobs, func(j *fakeJob) bool { return j.conclusion == c }) {
			return c
		}
	}
	return "success"
}

func (g *fakeGitHub) dispatch(r *http.Request) (int, any) {
	var body struct{ Inputs map[string]string }
	_ = json.NewDecoder(r.Body).Decode(&body)
	run := &fakeRun{label: body.Inputs["label"], attempt: 1}
	add := func(name, needs, script string) {
		run.jobs = append(run.jobs, &fakeJob{id: g.id(), name: name, needs: needs, script: script, status: "queued", attempt: 1})
	}
	if r.PathValue("file") == "lost.yml" {
		add("lost-1", "", "hold")
		add("lost-2", "", "hold")
		add("after-lost-1", "lost-1", "ok")
		add("keeper", "", "keep")
		add("real-failure", "", "fail")
	} else if body.Inputs["seconds"] == "3000" || r.PathValue("file") == "lost-one.yml" {
		add("one", "", "hold")
	} else {
		add("one", "", "ok")
	}
	id := g.id()
	g.runs[id] = run
	return 200, map[string]any{"workflow_run_id": id}
}

// rerun knows the two refusals that the trial is about: a run that goes on, and a job of an earlier attempt.
func (g *fakeGitHub) rerun(r *http.Request) (int, any) {
	for _, run := range g.runs {
		for _, j := range run.jobs {
			if j.id != number(r, "job") {
				continue
			}
			if !run.done() {
				return 403, map[string]any{"message": "The workflow run containing this job is already running"}
			}
			run.attempt++
			for _, k := range run.jobs {
				k.id = g.id()
				if k == j || k.needs == j.name {
					*k = fakeJob{id: k.id, name: k.name, needs: k.needs, script: "ok", status: "queued", attempt: run.attempt}
				}
			}
			return 201, nil
		}
	}
	return 403, map[string]any{"message": "Only jobs from the current attempt can be re-run"}
}

func (g *fakeGitHub) jobOf(runner string) (*fakeRun, *fakeJob) {
	for _, run := range g.runs {
		for _, j := range run.jobs {
			if j.runner == runner && j.status == "in_progress" {
				return run, j
			}
		}
	}
	return nil, nil
}

func (g *fakeGitHub) tell(label string, kind scaleset.MessageType, j *fakeJob, result string) {
	for _, s := range g.sets {
		if s.name == label {
			s.queue = append(s.queue, map[string]any{
				"messageType": kind, "jobDisplayName": j.name, "result": result, "runnerName": j.runner,
			})
		}
	}
}

func (g *fakeGitHub) complete(run *fakeRun, j *fakeJob, conclusion string) {
	was := j.status
	j.status, j.conclusion = "completed", conclusion
	if was != "queued" {
		g.tell(run.label, scaleset.MessageTypeJobCompleted, j, conclusion)
	}
	for _, k := range run.jobs {
		if k.needs == j.name && conclusion != "success" {
			k.status, k.conclusion = "completed", "skipped"
		}
	}
}

// step assigns waiting jobs to the scale set and withdraws those that no runner took.
func (g *fakeGitHub) step(s *fakeSet) (assignedJobs int) {
	for _, run := range g.runs {
		if run.label != s.name {
			continue
		}
		for _, j := range run.jobs {
			ready := j.needs == "" || slices.ContainsFunc(run.jobs, func(k *fakeJob) bool { return k.name == j.needs && k.conclusion == "success" })
			switch {
			case j.status == "assigned" && time.Since(j.since) > fakeWithdraw && j.tries < 3:
				j.status = "queued"
				g.tell(s.name, scaleset.MessageTypeJobCompleted, j, "canceled")
			case j.status == "queued" && ready && s.capacity > 0:
				j.status, j.since = "assigned", time.Now()
				j.tries++
				g.tell(s.name, scaleset.MessageTypeJobAssigned, j, "")
			}
			if j.status == "assigned" || j.status == "in_progress" {
				assignedJobs++
			}
		}
	}
	return assignedJobs
}

func (g *fakeGitHub) poll(w http.ResponseWriter, r *http.Request) {
	for range 100 {
		g.mu.Lock()
		s := g.sets[int(number(r, "set"))]
		if s == nil {
			g.mu.Unlock()
			break
		}
		s.capacity, _ = strconv.Atoi(r.Header.Get(scaleset.HeaderScaleSetMaxCapacity))
		n := g.step(s)
		if len(s.queue) > 0 {
			body, _ := json.Marshal(s.queue[:1])
			s.message++
			reply := map[string]any{
				"messageId": s.message, "messageType": "RunnerScaleSetJobMessages", "body": string(body),
				"statistics": scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: n},
			}
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(reply)
			return
		}
		g.mu.Unlock()
		if sleep(r.Context(), 10*time.Millisecond) != nil {
			return
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

// work gives a runner its job and notices when the runner is gone.
func (g *fakeGitHub) work(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var run *fakeRun
	var mine *fakeJob
	for mine == nil {
		if sleep(r.Context(), 10*time.Millisecond) != nil {
			return
		}
		g.mu.Lock()
		for _, s := range g.sets {
			for _, c := range g.runs {
				if !s.runners[name] || c.label != s.name || mine != nil {
					continue
				}
				if i := slices.IndexFunc(c.jobs, func(j *fakeJob) bool { return j.status == "assigned" }); i >= 0 {
					run, mine = c, c.jobs[i]
					mine.status, mine.runner, mine.started = "in_progress", name, time.Now()
					g.tell(s.name, scaleset.MessageTypeJobStarted, mine, "")
				}
			}
		}
		g.mu.Unlock()
	}
	_, _ = io.WriteString(w, mine.script+"\n")
	w.(http.Flusher).Flush()
	<-r.Context().Done()
	time.Sleep(fakeNotice)
	g.mu.Lock()
	defer g.mu.Unlock()
	if mine.runner == name && mine.status == "in_progress" {
		g.complete(run, mine, "failure")
	}
}

// fakeGoogle pretends to be the Compute Engine API and the metadata server, and runs the real agent as its VM.
type fakeGoogle struct {
	t      *testing.T
	url    string
	github string

	mu       sync.Mutex
	vm       *instance
	created  int
	body     map[string]any
	version  int
	guest    string
	agent    *exec.Cmd
	dir      string
	noAgent  bool
	mostSeen int // of metadata bytes in one value
}

func newFakeGoogle(t *testing.T, github string) *fakeGoogle {
	c := &fakeGoogle{t: t, github: github}
	mux := http.NewServeMux()
	zone := "/projects/my-ci-project/zones/europe-west1-b"
	answer := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			c.mu.Lock()
			status, body := f(r)
			c.mu.Unlock()
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		})
	}
	refuse := func(status int, text string) (int, any) {
		return status, map[string]any{"error": map[string]any{"message": text}}
	}
	done := map[string]any{"name": "op", "status": "RUNNING"}
	answer("GET "+zone+"/operations/op", func(*http.Request) (int, any) { return 200, map[string]any{"name": "op", "status": "DONE"} })
	answer("POST "+zone+"/instances", func(r *http.Request) (int, any) {
		if c.vm != nil {
			return refuse(409, "already exists")
		}
		b, _ := io.ReadAll(r.Body)
		c.vm = &instance{}
		_ = json.Unmarshal(b, c.vm)
		_ = json.Unmarshal(b, &c.body)
		c.created++
		c.version++
		c.boot()
		return 200, done
	})
	answer("GET "+zone+"/instances", func(*http.Request) (int, any) {
		if c.vm == nil {
			return 200, map[string]any{}
		}
		return 200, map[string]any{"items": []any{map[string]any{"name": c.vm.Name}}}
	})
	answer("GET "+zone+"/disks", func(*http.Request) (int, any) { return 200, map[string]any{} })
	answer("GET "+zone+"/instances/{name}", func(*http.Request) (int, any) {
		if c.vm == nil {
			return refuse(404, "not found")
		}
		vm := *c.vm
		vm.Metadata.Fingerprint = strconv.Itoa(c.version)
		return 200, vm
	})
	answer("GET "+zone+"/instances/{name}/serialPort", func(*http.Request) (int, any) { return 200, map[string]any{"contents": "boot"} })
	answer("DELETE "+zone+"/instances/{name}", func(*http.Request) (int, any) {
		if c.vm == nil {
			return refuse(404, "not found")
		}
		c.stop()
		return 200, done
	})
	answer("POST "+zone+"/instances/{name}/setMetadata", func(r *http.Request) (int, any) {
		var m metadata
		_ = json.NewDecoder(r.Body).Decode(&m)
		if m.Fingerprint != strconv.Itoa(c.version) {
			return refuse(412, "the fingerprint does not match")
		}
		for _, i := range m.Items {
			c.mostSeen = max(c.mostSeen, len(i.Value))
			if len(i.Value) > 256*1024 {
				return refuse(400, "value too large")
			}
		}
		c.vm.Metadata = m
		c.version++
		return 200, done
	})
	answer("GET "+zone+"/instances/{name}/getGuestAttributes", func(*http.Request) (int, any) {
		if c.guest == "" {
			return refuse(404, "no attributes")
		}
		return 200, map[string]any{"queryValue": map[string]any{"items": []any{map[string]any{"value": c.guest}}}}
	})
	mux.HandleFunc("GET /md/instance/attributes/orders", c.waitForOrders)
	answer("PUT /md/instance/guest-attributes/trial/report", func(r *http.Request) (int, any) {
		b, _ := io.ReadAll(r.Body)
		if len(b) > 256*1024 {
			return 413, nil
		}
		c.guest = string(b)
		return 200, nil
	})
	server := httptest.NewServer(mux)
	t.Cleanup(func() {
		c.mu.Lock()
		c.stop()
		c.mu.Unlock()
		server.CloseClientConnections()
		server.Close()
	})
	c.url = server.URL
	return c
}

func (c *fakeGoogle) waitForOrders(w http.ResponseWriter, r *http.Request) {
	for {
		c.mu.Lock()
		version, vm := strconv.Itoa(c.version), c.vm
		c.mu.Unlock()
		if vm != nil && version != r.URL.Query().Get("last_etag") {
			w.Header().Set("ETag", version)
			for _, i := range vm.Metadata.Items {
				if i.Key == "orders" {
					_, _ = io.WriteString(w, i.Value)
				}
			}
			return
		}
		if sleep(r.Context(), 10*time.Millisecond) != nil {
			return
		}
	}
}

func (c *fakeGoogle) boot() {
	c.dir = c.t.TempDir()
	if c.noAgent {
		return
	}
	runner := filepath.Join(c.dir, "runner")
	for _, f := range []string{"run.sh", "fake_runner.py"} {
		b, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			c.t.Fatal(err)
		}
		_ = os.MkdirAll(runner, 0o755)
		if err := os.WriteFile(filepath.Join(runner, f), b, 0o755); err != nil {
			c.t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(runner, ".ready"), nil, 0o644)
	agent := filepath.Join(c.dir, "agent.py")
	for _, i := range c.vm.Metadata.Items {
		if i.Key == "agent" {
			_ = os.WriteFile(agent, []byte(i.Value), 0o644)
		}
	}
	c.agent = exec.Command("bash", "-c", `python3 "$0" & wait`, agent)
	c.agent.Env = append(os.Environ(), "TRIAL_METADATA="+c.url+"/md", "TRIAL_RUNNER="+runner, "TRIAL_WORK="+c.dir+"/work",
		"TRIAL_RELEASE="+c.dir+"/release", "TRIAL_USER=", "TRIAL_FAKE="+c.github, "NO_PROXY=*", "no_proxy=*")
	c.agent.Stderr = os.Stderr
	if err := c.agent.Start(); err != nil {
		c.t.Fatal(err)
	}
}

// stop deletes the VM with everything that runs on it.
func (c *fakeGoogle) stop() {
	if c.vm == nil {
		return
	}
	if c.agent != nil {
		_ = exec.Command("pkill", "-KILL", "-f", c.dir+"/agent.py").Run()
		_ = c.agent.Wait()
		_ = exec.Command("pkill", "-KILL", "-f", c.dir+"/work").Run()
	}
	c.vm, c.agent, c.guest = nil, nil, ""
}

func (g *fakeGitHub) leftSets() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var names []string
	for _, s := range g.sets {
		names = append(names, s.name)
	}
	return names
}

func has(s any, part string) bool { return strings.Contains(fmt.Sprint(s), part) }
