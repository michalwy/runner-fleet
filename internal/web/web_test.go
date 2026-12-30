package web_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func fleet() status.Fleet {
	n4d := status.Machine{Type: "n4d-standard-4", Zone: "europe-west1-b", Spot: true}
	e2 := status.Machine{Type: "e2-standard-4", Zone: "europe-west1-c"}
	q := status.Queue{
		Repository: "example/app", Profile: "fleet", Listening: true, Waiting: 3, Running: 2, Missing: 1, Answered: now.Add(-20 * time.Second),
		Totals: status.Totals{Finished: map[string]int{"succeeded": 41, "failed": 3}, Lost: 1},
	}
	q.Totals.Waits.Add(4 * time.Second)
	q.Totals.Waits.Add(75 * time.Second)
	q.Totals.Waits.Add(24 * time.Hour)
	return status.Fleet{
		Name: "example", Now: now, Active: true, MaxVMs: 2, VMHours: 12.34, MaxVMHours: 100, CloudAnswered: now.Add(-10 * time.Second),
		Queues: []status.Queue{q},
		Profiles: []status.Profile{
			{
				Name: "fleet", IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, WaitForSlot: 10 * time.Minute,
				Active: "fast", Default: "cheap", Until: now.Add(150 * time.Minute),
				Variants: []status.Variant{
					{Name: "cheap", Sharing: status.Sharing{Slots: 2, JobMemory: 6 << 30}, Candidates: []status.Candidate{{Tier: 1, Machine: e2}}, VMHours: 2.34},
					{
						Name: "fast", Sharing: status.Sharing{Slots: 2, JobMemory: 6 << 30, DockerMemory: 4 << 30}, VMHours: 10,
						Candidates: []status.Candidate{{Tier: 1, Machine: n4d, AloneUntil: now.Add(4 * time.Minute), Reason: "no capacity"}, {Tier: 1, Machine: e2}, {Tier: 2, Machine: e2}},
					},
				},
			},
			{
				Name: "fleet-release", IdleTimeout: 2 * time.Minute, MaxAge: 12 * time.Hour,
				Variants: []status.Variant{{Sharing: status.Sharing{Slots: 1, JobMemory: 12 << 30}, Candidates: []status.Candidate{{Tier: 1, Machine: e2}}}},
			},
		},
		VMs: []status.VM{
			{
				Name: "example-1a", Profile: "fleet", Variant: "fast", Machine: n4d, State: status.Ready, Created: now.Add(-130 * time.Minute), Slots: 2,
				Runners: []status.Runner{
					{Name: "example-1a-1", Repository: "example/app", Busy: true, Job: "test <b>&", URL: "https://github.com/example/app/actions/runs/1"},
					{Name: "example-1a-2", Repository: "example/app", Busy: true},
				},
			},
			{Name: "example-2b", Profile: "fleet", Variant: "cheap", Drained: "variant fast is active", Machine: e2, State: status.Ready, Created: now.Add(-30 * time.Second), IdleSince: now, Slots: 2},
		},
	}
}

func server(f func() status.Fleet) http.Handler {
	return newServer(f)
}

func newServer(f func() status.Fleet) *web.Server {
	log := status.NewLog(slog.DiscardHandler)
	l := slog.New(log)
	l.Info("create VM", "vm", "example-1a", "reason", "3 jobs without a runner, 0 free slots")
	l.Error("job lost", "vm", "example-9f")
	l.Error("job lost", "vm", "example-9f")
	return web.New(f, log, "test")
}

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	b, _ := io.ReadAll(w.Result().Body)
	if strings.Contains(string(b), ` style="`) {
		t.Errorf("%s has a style in an element, which the policy of the page forbids", path)
	}
	return w.Code, string(b)
}

var times = regexp.MustCompile(`</?time[^>]*>| data-at="[^>]*`)

// untimed leaves out the marks around the times, so only their text is left.
func untimed(page string) string { return times.ReplaceAllString(page, "") }

// TestMixedSizes has a variant whose VMs have different numbers of slots. Then each kind of VM says its own.
func TestMixedSizes(t *testing.T) {
	f := fleet()
	f.Profiles[0].Variants[0].Candidates[0].Own = &status.Sharing{Slots: 5, JobMemory: 3 << 30, DockerMemory: 1 << 30}
	h := newServer(func() status.Fleet { return f })
	h.Switch = func(context.Context, string, string, time.Time) error { return nil }
	_, page := get(t, h, "/")
	if !strings.Contains(page, `<td class="n">5</td><td class="n">3 GB</td><td class="n">1 GB</td>`) || strings.Count(page, `<th class="n" title="Jobs per VM">Slots</th>`) != 2 {
		t.Error("the page does not say how many jobs a large VM has")
	}
	code, page := get(t, signedIn(t, h), "/switch?profile=fleet")
	if want := `<td class="n">5</td><td class="n">3 GB</td><td class="n">1 GB</td>`; code != 200 || !strings.Contains(page, want) {
		t.Errorf("status %d, and the page of the switch lacks %q", code, want)
	}
}

// TestPricesOnPage has a variant that is chosen by cost.
func TestPricesOnPage(t *testing.T) {
	f := fleet()
	v := &f.Profiles[0].Variants[1]
	v.ChooseBy, v.Similar, v.MaxPrice = "cost", 0.1, 0.3
	v.Candidates[0].Price, v.Candidates[0].PriceFrom, v.Candidates[0].JobTime, v.Candidates[0].Cost = 0.0512, now, 0.75, 0.0192
	v.Candidates[1].Price, v.Candidates[1].JobTime, v.Candidates[1].TooDear, v.Candidates[1].Tier = 0.4, 1, true, 0
	f.VMs[0].Price, f.VMs[0].JobTime, f.VMs[0].ChosenBy, f.VMs[0].Choice = 0.0512, 1.25, "cost", "the lowest cost: because"
	f.VMs[1].ChosenBy, f.VMs[1].Choice = "order", "without a price, the only one of tier 1"
	f.PriceProblems = []status.PriceProblem{{Cloud: "google", Since: now.Add(-time.Hour), Reason: "it needs a permission"}}
	h := newServer(func() status.Fleet { return f })
	h.Switch = func(context.Context, string, string, time.Time) error { return nil }
	_, page := get(t, h, "/")
	for _, want := range []string{
		`<td class="n">0.0512<span class="past quiet">–</span></td>`, `<td class="n">0.75</td><td class="n">0.0192</td>`, `<td class="n">0.4000<span class="past quiet">–</span></td><td class="n"><span class="quiet" title="The price is from the configuration">config</span></td>`, `title="Not used now: its price is above max_price">too dear</td>`,
		`<span class="quiet" title="Not known">–</span>`, "Those within 10 % of it count as equal", "None above 0.3 USD an hour is used.",
		`title="Chosen for this: the lowest cost: because">`, `title="Chosen for this: without a price, the only one of tier 1">`, "Not all prices of google can be read", "it needs a permission",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if _, form := get(t, signedIn(t, h), "/switch?profile=fleet"); !strings.Contains(form, `<td class="n">0.0512</td>`) || !strings.Contains(form, "above max_price</span>") {
		t.Error("the page of the switch lacks the prices")
	}
	if _, text := get(t, h, "/metrics"); !strings.Contains(text, `type="n4d-standard-4",zone="europe-west1-b",spot="true"} 0.0512`) {
		t.Error("the metrics lack the price")
	}
}

func TestPage(t *testing.T) {
	code, page := get(t, server(fleet), "/")
	if code != 200 {
		t.Fatalf("status %d: %s", code, page)
	}
	if path := os.Getenv("RUNNER_FLEET_TEST_PAGE"); path != "" { // to look at it
		_ = os.WriteFile(path, []byte(page), 0o600)
	}
	if n := strings.Count(page, `<tbody class="active">`); n != 1 {
		t.Errorf("%d variants are marked as active", n)
	}
	marked := page
	page = untimed(page)
	for _, want := range []string{
		"● Working", "test &lt;b&gt;&amp;</a>", `href="https://github.com/example/app/actions/runs/1"`, "2h 10m", "n4d-standard-4 Spot",
		"There are 2 VMs, and max_vms is 2.", `because a VM of this kind failed: no capacity"`, "4m00s</td>", "3 jobs without a runner", "12.3 <small>of 100",
		"<dt>Wait for a slot</dt><dd>up to 10m</dd>", "<dt>Soft limit of VMs for each variant</dt><dd>none</dd>", "soft limit of VMs: none",
		`<b>fast</b> <span><b class="good">● active</b> for 2h 30m more, then cheap</span>`, `<b>cheap</b> <span><span class="quiet">default</span></span>`,
		" n4d-standard-4</td><td>Spot</td>", " e2-standard-4</td><td>on demand</td>", "Gets no new job: variant fast is active",
		"<tr><td>2</td>", "Of those with the same number, one is drawn",
		`Active for fleet</h2><p>fast <small>for 2h 30m more`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if want := `<time datetime="2026-12-01T09:50:00.000Z" title="Tue 1 Dec, 09:50:00 UTC">2h 10m</time> old`; !strings.Contains(marked, want) {
		t.Errorf("the page lacks %q", want)
	}
	if code, _ := get(t, server(fleet), "/style.css"); code != 200 {
		t.Errorf("style: %d", code)
	}
	if code, _ := get(t, server(fleet), "/page.html"); code != 404 {
		t.Errorf("the template is served: %d", code)
	}
}

// The browser runs the script of the page and no other.
func TestScript(t *testing.T) {
	w := httptest.NewRecorder()
	server(fleet).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	_, rest, _ := strings.Cut(w.Body.String(), "<script>")
	script, _, _ := strings.Cut(rest, "</script>")
	sum := sha256.Sum256([]byte(script))
	want := "script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "';"
	if got := w.Header().Get("Content-Security-Policy"); !strings.Contains(script, "fetch(") || !strings.Contains(got, want) {
		t.Errorf("the policy %q lacks %q", got, want)
	}
	if n := strings.Count(w.Body.String(), "<script"); n != 1 {
		t.Errorf("%d scripts", n)
	}
	for _, part := range []string{`data-seen="12:00:00 UTC"`, `data-now="2026-12-01T12:00:00.000Z"`, `id="lost"`, `<span aria-live="off"></span>`, `<noscript><meta http-equiv="refresh"`} { // the script needs them
		if !strings.Contains(w.Body.String(), part) {
			t.Errorf("the page lacks %q", part)
		}
	}
}

// Right after the start hardly anything is known.
func TestEmpty(t *testing.T) {
	h := server(func() status.Fleet { return status.Fleet{Name: "example", Now: now} })
	for _, path := range []string{"/", "/metrics", "/healthz"} {
		if code, body := get(t, h, path); code != 200 {
			t.Errorf("%s: %d: %s", path, code, body)
		}
	}
	if _, page := get(t, h, "/"); !strings.Contains(page, "Decides nothing now") {
		t.Error("the page does not say that nothing works")
	}
}

// A controller that waits for its turn knows nothing about the VM hours, so the page must not blame them.
func TestWaitsForTheOther(t *testing.T) {
	_, page := get(t, server(func() status.Fleet {
		return status.Fleet{Name: "example", Now: now, WaitsFor: "example/app (fleet)", MaxVMHours: 80, AssumedHours: 80}
	}), "/")
	if !strings.Contains(page, "Waits for GitHub to take over") || !strings.Contains(page, "another session for example/app (fleet)") || strings.Contains(page, "used up") {
		t.Error("the page does not say what the controller waits for")
	}
}

// A runner has a job, and GitHub has not said which.
func TestJobWithoutAName(t *testing.T) {
	f := status.Fleet{Name: "example", Now: now, Active: true, Profiles: []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}}}
	f.VMs = []status.VM{{Name: "example-1", Profile: "fleet", State: status.Ready, Slots: 2, Runners: []status.Runner{{Name: "example-1-ab", Busy: true}}}, {Name: "example-2", Profile: "fleet", State: status.Ready, Slots: 1}}
	f.Current = []status.Current{
		{Name: "lint", Repository: "example/app", Queued: now.Add(-20 * time.Second)}, {Name: "test", Repository: "example/app", Queued: now.Add(-30 * time.Second), Starting: true},
		{Repository: "example/app", Runner: "example-1-cd", Started: now.Add(-10 * time.Second)},
		{Repository: "example/app", Queued: now.Add(-3 * time.Second)}, {Repository: "example/app"}, // GitHub has only counted them
	}
	_, page := get(t, server(func() status.Fleet { return f }), "/")
	for text, want := range map[string]int{`</i> waiting</span>`: 3, `</i> starting</span>`: 1, `</i> running</span>`: 1, ">name follows</span>": 4, `<td title="Not known yet">–</td>`: 1, "a job</": 0, `<span class="state working"`: 1, `<span class="state idle"`: 1} {
		if n := strings.Count(page, text); n != want {
			t.Errorf("%q is in the page %d times, want %d", text, n, want)
		}
	}
}

func TestDryRun(t *testing.T) {
	h := server(func() status.Fleet { return status.Fleet{Name: "example", Now: now, DryRun: true} })
	if _, page := get(t, h, "/"); !strings.Contains(page, "Dry run: the jobs are real") {
		t.Error("the page does not say that nothing is real")
	}
	if _, text := get(t, h, "/metrics"); !strings.Contains(text, "runner_fleet_dry_run 1\n") {
		t.Error("the metrics do not say that nothing is real")
	}
}

func TestMetrics(t *testing.T) {
	_, text := get(t, server(fleet), "/metrics")
	if path := os.Getenv("RUNNER_FLEET_TEST_METRICS"); path != "" {
		_ = os.WriteFile(path, []byte(text), 0o600)
	}
	for _, want := range []string{
		"runner_fleet_active 1",
		`runner_fleet_jobs{repository="example/app",profile="fleet",state="waiting"} 3`,
		`runner_fleet_jobs_finished_total{repository="example/app",profile="fleet",result="failed"} 3`,
		`runner_fleet_job_wait_seconds_bucket{repository="example/app",profile="fleet",le="15"} 1`,
		`runner_fleet_job_wait_seconds_bucket{repository="example/app",profile="fleet",le="120"} 2`,
		`runner_fleet_job_wait_seconds_bucket{repository="example/app",profile="fleet",le="+Inf"} 3`,
		`runner_fleet_job_wait_seconds_count{repository="example/app",profile="fleet"} 3`,
		`runner_fleet_vms{profile="fleet",variant="cheap",state="ready"} 1`,
		`runner_fleet_variant_active{profile="fleet",variant="fast"} 1`,
		`runner_fleet_variant_active{profile="fleet",variant="cheap"} 0`,
		`runner_fleet_variant_vm_hours{profile="fleet",variant="fast"} 10`,
		`runner_fleet_slots{profile="fleet",state="busy"} 2`,
		`runner_fleet_slots{profile="fleet",state="free"} 0`,
		"runner_fleet_cloud_answered_timestamp_seconds 1796126390",
		`runner_fleet_errors_total{kind="job lost"} 2`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("the metrics lack %s", want)
		}
	}
}

// With several clouds each has its own time, and people see which one does not answer.
func TestClouds(t *testing.T) {
	f := fleet()
	f.Clouds = []status.Cloud{
		{Name: "aws", MaxVMs: 1, Since: now.Add(-3 * time.Minute), Problem: "no token", Effect: "1 is counted.", Unknown: 1},
		{Name: "google", Answered: now.Add(-10 * time.Second)},
	}
	h := server(func() status.Fleet { return f })
	_, text := get(t, h, "/metrics")
	for _, want := range []string{
		"runner_fleet_active 1", `runner_fleet_cloud_answered_timestamp_seconds{cloud="aws"} 0`, `runner_fleet_cloud_answered_timestamp_seconds{cloud="google"} 1796126390`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if _, page := get(t, h, "/"); !strings.Contains(page, "No answer from aws for ") || !strings.Contains(page, "1 is counted. The reason: no token") || strings.Contains(page, "No answer from google") {
		t.Error("the page does not say which cloud is silent")
	}
	f.Clouds = f.Clouds[1:]
	if _, text := get(t, h, "/metrics"); !strings.Contains(text, "runner_fleet_cloud_answered_timestamp_seconds 1796126390\n") {
		t.Error("with one cloud the metric is not what it was")
	}
}

func TestIncompleteHours(t *testing.T) {
	h := server(func() status.Fleet {
		return status.Fleet{Name: "example", Now: now, VMHours: 12, MaxVMHours: 40, AssumedHours: 30.5, HoursProblem: "The cloud forgot them."}
	})
	_, page := get(t, h, "/")
	for _, want := range []string{`title="Incomplete, +30.5 assumed. The cloud forgot them.">▲`, "30.5 more are assumed", "▲ No new VMs: the VM hours are used up"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if _, text := get(t, h, "/metrics"); !strings.Contains(text, "runner_fleet_vm_hours_assumed 30.5\n") {
		t.Error("the metrics lack the assumed hours")
	}
	const lost = "more VM hours in 24 hours are in no variant"
	f := fleet()
	f.NoVariant = 7.25
	if _, page := get(t, server(func() status.Fleet { return f }), "/"); !strings.Contains(page, "7.2 "+lost) {
		t.Error("the page does not say how many hours are in no variant")
	}
	if _, page := get(t, server(fleet), "/"); strings.Contains(page, "Incomplete") || strings.Contains(page, "used up") || strings.Contains(page, lost) {
		t.Error("complete hours are called incomplete")
	}
}
