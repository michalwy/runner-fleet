package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/choices"
	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/dryrun"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

const example = "../../config.example.yaml"

func TestCheck(t *testing.T) {
	var out strings.Builder
	if err := start([]string{"check", "-config", example}, &out); err != nil {
		t.Fatal(err)
	}
	if err := start([]string{"check", "-config", "main.go"}, &out); err == nil {
		t.Error("no error for a file that is no configuration")
	}
}

func TestSimulate(t *testing.T) {
	jobs := filepath.Join(t.TempDir(), "jobs.csv")
	if err := os.WriteFile(jobs, []byte("queued,seconds\n2026-12-01T12:00:00Z,600\n2026-12-01T12:00:00Z,600\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	args := []string{"simulate", "-config", example, "-profile", "fleet", "-jobs", jobs, "-slots", "1,2", "-idle-timeout", "2m,5m", "-price", "0.1"}
	if err := start(args, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("%d lines, want a header and four:\n%s", len(lines), out.String())
	}
	if one, two := strings.Fields(lines[1]), strings.Fields(lines[3]); one[6] != "2" || two[6] != "1" {
		t.Errorf("one slot must need two VMs, two slots one:\n%s", out.String())
	}
	out.Reset()
	if err := start([]string{"simulate", "-config", example, "-profile", "fleet", "-jobs", jobs, "-wait-for-slot", "0,90s,forever", "-soft-max-vms", "0,2", "-soft-max-wait", "7m"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "1m30s") || !strings.Contains(out.String(), "forever") || strings.Count(out.String(), "2, 7m") != 3 {
		t.Errorf("not all times are there:\n%s", out.String())
	}
	out.Reset()
	if err := start([]string{"simulate", "-config", "../../internal/config/testdata/earlier/all-fields.yaml", "-profile", "fleet-release", "-jobs", jobs}, &out); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(out.String(), "\n"); len(lines) < 2 || strings.Fields(lines[1])[0] != "1-3" {
		t.Errorf("the VMs have 1 or 3 slots:\n%s", out.String())
	}
}

// TestServe checks that the configuration arrives where it should. The controller has its own tests.
func TestServe(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Status = nil // a real port stops the pretended clock; it has a test of its own
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, google: w.URL + "/compute/v1", tokens: w.Tokens()}
		serve := func(ctx context.Context) error {
			return serve(ctx, c, pretend.AppKey(), to, slog.New(slog.DiscardHandler))
		}
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
		defer stop()
		w.GitHub.Queue("test", "fleet", time.Minute)
		if err := serve(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("ended with %v", err)
		}
		if len(w.Google.All()) != 1 {
			t.Fatalf("%d VMs, want 1", len(w.Google.All()))
		}
		m := w.Google.All()[0]
		inTier := m.Zone == "europe-west1-b" || m.Zone == "europe-west1-c" // one of them is drawn
		if m.Type != "n4d-standard-4" || !inTier || !m.Spot || !strings.HasPrefix(m.Name, "example-") {
			t.Errorf("a wrong VM: %+v", m)
		}
		if limit := m.Body["scheduling"].(map[string]any)["maxRunDuration"].(map[string]any)["seconds"]; limit != "64800" {
			t.Errorf("Google deletes it after %v seconds, want 18 hours", limit)
		}
		m.Vanish()

		w.GitHub.SetPublic("example/app", true)
		w.GitHub.SetPublic("example/api", true)
		if err := serve(t.Context()); !errors.Is(err, controller.ErrPublic) {
			t.Errorf("a public repository: %v", err)
		}
	})
}

// TestServeAWS checks the same for a fleet that has only AWS.
func TestServeAWS(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Status, c.Provider.Google = nil, nil
	c.Provider.AWS = &config.AWS{
		Bucket: "my-ci-mailbox", BucketRegion: "eu-central-1", Subnet: "ci", SecurityGroup: "runner-fleet", Image: "runner-fleet",
		InstanceProfile: "runner-fleet-vm", ScheduleRole: "arn:aws:iam::123456789012:role/runner-fleet-schedule", DiskGB: 60,
	}
	for name, p := range c.Profiles {
		p.VMs = []config.Tier{{{Type: "m7i.xlarge", Zone: "eu-central-1a", Spot: true, DiskType: "gp3"}}}
		c.Profiles[name] = p
	}
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, aws: w.Keys(), awsAt: w.Endpoint}
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
		defer stop()
		w.GitHub.Queue("test", "fleet", time.Minute)
		if err := serve(ctx, c, pretend.AppKey(), to, slog.New(slog.DiscardHandler)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("ended with %v", err)
		}
		if len(w.AWS.All()) != 1 {
			t.Fatalf("%d VMs, want 1; %v", len(w.AWS.All()), w.AWS.Faults)
		}
		if m := w.AWS.All()[0]; m.Type != "m7i.xlarge" || m.Zone != "eu-central-1a" || !m.Spot || !strings.HasPrefix(m.Name, "example-") {
			t.Errorf("a wrong VM: %+v", m)
		}
		w.AWS.All()[0].Vanish()
	})
}

// TestServeVerda checks the same for Verda, with the guard, which reads the same file.
func TestServeVerda(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	c.Status, c.Provider.Google = nil, nil
	c.Provider.Verda = &config.Verda{
		ClientIDFile: file("id", "client"), ClientSecretFile: file("secret", "pretended\n"), AccessKeyFile: file("access", "bucket-key"), SecretKeyFile: file("key", "pretended"),
		Bucket: "my-ci-mailbox", BucketRegion: "eu-north-3", Image: "24.04.base", Bundle: "runner-fleet/bundle", DiskGB: 60,
		MinBalance: new(5.0), GuardWithin: new(config.Duration(time.Hour)), SpotMinCommitment: true,
	}
	for name, p := range c.Profiles {
		p.VMs = []config.Tier{{{Type: "CPU-TURIN.4V.16G", Zone: "FIN-01", Spot: true, DiskType: "NVMe"}}}
		c.Profiles[name] = p
	}
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		c.Provider.Verda.BucketEndpoint = w.URL + "/verda/s3"
		log := slog.New(slog.DiscardHandler)
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, verda: w.URL + "/verda/v1"}
		if err := to.signIn(t.Context(), c.Provider); err != nil {
			t.Error(err)
		}
		run := func() {
			ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
			defer stop()
			if err := serve(ctx, c, pretend.AppKey(), to, log); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("ended with %v", err)
			}
		}
		w.GitHub.Queue("test", "fleet", time.Minute)
		run()
		if n := len(w.Verda.All()); n != 0 {
			t.Errorf("%d VMs without a guard", n)
		}
		if err := guard(t.Context(), c, to, log); err != nil {
			t.Error(err)
		}
		run()
		if len(w.Verda.All()) != 1 || len(w.Verda.Faults) > 0 {
			t.Fatalf("%d VMs, want 1; %v", len(w.Verda.All()), w.Verda.Faults)
		}
		m := w.Verda.All()[0]
		if m.Type != "CPU-TURIN.4V.16G" || m.Zone != "FIN-01" || !m.Spot || !strings.HasPrefix(m.Name, "example-") || m.Body["spot_min_commitment"] != true ||
			m.Body["os_volume"].(map[string]any)["size"] != 60.0 {
			t.Errorf("a wrong VM: %+v", m)
		}
		time.Sleep(19 * time.Hour) // no controller runs, and the VM is older than it may be
		if err := guard(t.Context(), c, to, log); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		if vms := w.Verda.VMs(); len(vms) > 0 {
			t.Errorf("the guard has left %v", vms)
		}
	})
	if err := os.Remove(c.Provider.Verda.SecretKeyFile); err != nil {
		t.Fatal(err)
	}
	if err := new(outside).signIn(t.Context(), c.Provider); err == nil {
		t.Error("no error at the start without the key of the only cloud")
	}
	c.Provider.Verda = nil
	if err := guard(t.Context(), c, outside{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Error("a guard with nothing to guard says nothing")
	}
}

// TestChosenVariant starts with a choice that somebody wrote into the file, and switches back.
func TestChosenVariant(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Status = nil
	p := c.Profiles["fleet"]
	fast := p.Variant
	fast.VMs = fast.VMs[1:]
	p.Variants, p.DefaultVariant, p.Variant = map[string]config.Variant{"cheap": p.Variant, "fast": fast}, "cheap", config.Variant{}
	c.Profiles["fleet"] = p
	place := choices.File{Path: filepath.Join(t.TempDir(), "choices")}
	c.Choices = new(config.Choices)
	c.Choices.File = &struct {
		Path string `yaml:"path"`
	}{place.Path}
	if err := place.Save(t.Context(), choices.Choices{Profiles: map[string]choices.Choice{"fleet": {Variant: "fast"}}}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, google: w.URL + "/compute/v1", tokens: w.Tokens()}
		ended := make(chan error)
		ctx, stop := context.WithCancel(t.Context())
		go func() {
			ended <- serve(ctx, c, pretend.AppKey(), to, slog.New(slog.DiscardHandler))
		}()
		w.GitHub.Queue("test", "fleet", 10*time.Minute)
		time.Sleep(2 * time.Minute)
		if err := os.WriteFile(place.Path, []byte("{}"), 0o600); err != nil {
			t.Error(err)
		}
		time.Sleep(2 * time.Minute) // the file is read every minute
		w.GitHub.Queue("test", "fleet", time.Minute)
		time.Sleep(2 * time.Minute)
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
		all := w.Google.All()
		if len(all) != 2 || all[0].Type != "e2-standard-4" || all[1].Type != "n4d-standard-4" {
			t.Errorf("want a VM of the variant fast and then one of the default: %d VMs", len(all))
		}
		for _, m := range all {
			m.Vanish()
		}
		time.Sleep(time.Hour)
	})
}

// TestChosenSetting starts with a setting that somebody changed, and goes back to the configuration.
func TestChosenSetting(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Status = nil
	place := choices.File{Path: filepath.Join(t.TempDir(), "choices")}
	c.Choices = new(config.Choices)
	c.Choices.File = &struct {
		Path string `yaml:"path"`
	}{place.Path}
	if err := place.Save(t.Context(), choices.Choices{Settings: map[string]string{"profiles.fleet.wait_for_slot": "forever"}}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, google: w.URL + "/compute/v1", tokens: w.Tokens()}
		ended := make(chan error)
		ctx, stop := context.WithCancel(t.Context())
		go func() {
			ended <- serve(ctx, c, pretend.AppKey(), to, slog.New(slog.DiscardHandler))
		}()
		slots := c.Profiles["fleet"].Slots
		for range slots + 1 {
			w.GitHub.Queue("test", "fleet", time.Minute)
		}
		time.Sleep(2 * time.Minute)
		if n := len(w.Google.All()); n != 1 {
			t.Errorf("want one VM of %d slots, because one more job waits for a slot, got %d VMs", slots, n)
		}
		if err := os.WriteFile(place.Path, []byte("{}"), 0o600); err != nil {
			t.Error(err)
		}
		time.Sleep(2 * time.Minute) // the file is read every minute
		if n := len(w.Google.All()); n != 2 {
			t.Errorf("want a second VM as soon as no job waits for a slot, got %d VMs", n)
		}
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
		for _, m := range w.Google.All() {
			m.Vanish()
		}
		time.Sleep(time.Hour)
	})
}

// TestDryRun needs neither Google nor a status page of GitHub's scale sets. What it does with jobs is tested in its package.
func TestDryRun(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Status = nil
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
			if r.Method != http.MethodGet && !strings.HasSuffix(r.URL.Path, "/access_tokens") || strings.HasPrefix(r.URL.Path, "/compute") {
				t.Errorf("a dry run changes something: %s %s", r.Method, r.URL.Path)
			}
			return pretend.None
		})
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, imagined: dryrun.New()}
		w.GitHub.Queue("test", "fleet", time.Minute)
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Minute)
		defer stop()
		var lines strings.Builder
		if err := serve(ctx, c, pretend.AppKey(), to, slog.New(slog.NewTextHandler(&lines, nil))); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		if !strings.Contains(lines.String(), "create VM") || strings.Contains(lines.String(), "level=ERROR") {
			t.Errorf("the log:\n%s", lines.String())
		}
	})
	if err := start([]string{"run", "-config", example, "-label", "fleet=ubuntu-24.04"}, new(strings.Builder)); err == nil || !strings.Contains(err.Error(), "-dry-run") {
		t.Errorf("a label without a dry run: %v", err)
	}
}

func TestPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	for content, want := range map[string]string{"correct horse battery\n": "correct horse battery", "short\n": "", " with spaces 12 ": " with spaces 12 "} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readPassword(path); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", content, got, err)
		}
	}
	if _, err := readPassword(path + "-missing"); err == nil {
		t.Error("no error without a file")
	}
}

func TestListen(t *testing.T) {
	lines := status.NewLog(slog.DiscardHandler)
	server := web.New(func() status.Fleet { return status.Fleet{Name: "example"} }, lines, version())
	stop, err := listen(t.Context(), "127.0.0.1:0", server, slog.New(lines))
	if err != nil {
		t.Fatal(err)
	}
	address := lines.Last(1)[0].Details[0].Value
	resp, err := http.Get("http://" + address + "/healthz") //nolint:noctx // a test
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}
	if _, err := listen(t.Context(), address, server, slog.New(lines)); err == nil {
		t.Error("two servers have the same address")
	}
	stop()
	if stop, err = listen(t.Context(), address, server, slog.New(lines)); err != nil {
		t.Errorf("the address is not free after the end: %v", err)
	} else {
		stop()
	}
}

// TestServeRoute checks that a workflow gets an answer where its jobs should run, and that the jobs elsewhere count for it.
func TestServeRoute(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	c.Status, c.Elsewhere = nil, &config.Elsewhere{MaxCallsPerHour: 1000}
	c.Repositories[0].Route = true
	hosted := config.Target{Place: config.GitHubPlace}
	c.Route = &config.Route{
		Label: "fleet-route", Limits: []config.RouteLimit{{Target: hosted, MaxJobs: 2}},
		Kinds: map[string]config.Kind{"test": {Places: config.Ways{{Target: hosted, RunsOn: "ubuntu-24.04"}, {Target: config.Target{Profile: "fleet"}, Step: 1}}}},
	}
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		to := outside{client: w.Client, github: github.Address{Web: w.URL, API: w.URL + "/api/v3"}, google: w.URL + "/compute/v1", tokens: w.Tokens()}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan error)
		w.GitHub.Queue("other", "ubuntu-24.04", time.Minute)
		go func() { done <- serve(ctx, c, pretend.AppKey(), to, slog.New(slog.DiscardHandler)) }()
		time.Sleep(3 * time.Minute)
		ask := &pretend.Job{Name: "route", Label: "fleet-route", Inputs: map[string]string{"jobs": "a: test\nb: test"}}
		w.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{ask}})
		time.Sleep(5 * time.Second)
		w.GitHub.Lock()
		if ask.Outputs["runs-on"] != `{"a":"ubuntu-24.04","b":"fleet"}` {
			t.Errorf("%s with %v, %q", ask.Status, ask.Outputs, ask.Note)
		}
		w.GitHub.Unlock()
		if n := len(w.Google.All()); n != 0 {
			t.Errorf("%d VMs for a question", n)
		}
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if n := w.GitHub.Runners(); n != 0 {
			t.Errorf("%d runners are left", n)
		}
	})
}
