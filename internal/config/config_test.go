package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

const example = "../../config.example.yaml"

func TestExample(t *testing.T) {
	c, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["fleet"]
	if p.JobMemory != 6<<30 || time.Duration(p.IdleTimeout) != 5*time.Minute || !p.VMs[0][0].Spot || p.VMs[1][0].Spot {
		t.Errorf("read wrongly: %+v", p)
	}
	if len(c.Profiles) != 2 || len(c.Repositories) != 2 || c.Repositories[0].Priority != 10 || c.Repositories[1].Priority != 0 {
		t.Errorf("read wrongly: %+v", c)
	}
	if p.VMs[0][0].DiskType != "hyperdisk-balanced" || p.VMs[1][0].DiskType != "pd-balanced" {
		t.Errorf("disk types: %+v", p.VMs)
	}
}

func TestTiers(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	const one = "- { type: e2-standard-4, zone: europe-west1-b }    # spot"
	with := func(tier string) (*Config, error) {
		text := strings.Replace(string(b), one, "- "+tier+" # spot", 1)
		if text == string(b) {
			t.Fatal("the candidate is not in the example")
		}
		return Parse([]byte(text))
	}
	c, err := with("[ { type: a, zone: europe-west1-b, spot: true }, { type: b, zone: europe-west1-c, disk_type: c } ]")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for tier, vm := range c.Profiles["fleet"].Candidates() {
		got = append(got, fmt.Sprintf("%d %s %s", tier, vm.Type, vm.DiskType))
	}
	if got, want := strings.Join(got, ", "), "1 n4d-standard-4 hyperdisk-balanced, 1 n4d-standard-4 hyperdisk-balanced, 2 a pd-balanced, 2 b c"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	for tier, want := range map[string]string{
		"[]": "profiles.fleet.vms[1]: need at least one",
		"[ { type: a, zone: europe-west1-b }, { type: b, zone: b } ]": "profiles.fleet.vms[1][1].zone",
		"[ { type: a, zone: europe-west1-b, sport: true } ]":          "sport",
		"{ type: a, zone: europe-west1-b, sport: true }":              "sport",
		"[ [ { type: a, zone: europe-west1-b } ] ]":                   "line",
		"n4d-standard-4": "line",
	} {
		if _, err := with(tier); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want an error with %q, got %v", tier, want, err)
		}
	}
}

func TestWaitForSlot(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]time.Duration{"0s": 0, "10m": 10 * time.Minute, "forever": policy.Forever} {
		c, err := Parse([]byte(strings.Replace(string(b), "wait_for_slot: 0s", "wait_for_slot: "+text, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Policy().Profiles["fleet"].WaitForSlot; got != want {
			t.Errorf("%s was read as %s", text, got)
		}
	}
}

func TestSoftLimit(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	with := func(text string) (*Config, error) {
		return Parse([]byte(strings.Replace(string(b), "  # soft_max_vms: 2 ", text+" # ", 1)))
	}
	c, err := with("  soft_max_vms: 2")
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Policy(); s.SoftMaxVMs != 2 || s.SoftMaxWait != 15*time.Minute {
		t.Errorf("read wrongly: %+v", s)
	}
	for _, text := range []string{"  soft_max_vms: 9", "  soft_max_vms: -1", "  soft_max_wait: -1m"} {
		if _, err := with(text); err == nil || !strings.Contains(err.Error(), "limits.soft_max") {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestDefaults(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for line := range strings.Lines(string(b)) {
		if !strings.Contains(line, "# default") {
			kept = append(kept, line)
		}
	}
	c, err := Parse([]byte(strings.Join(kept, "")))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["fleet"]
	if *p.MaxRetries != 3 || p.IdleTimeout != Duration(5*time.Minute) || p.MaxAge != Duration(12*time.Hour) || c.Provider.Google.DiskGB != 50 {
		t.Errorf("defaults: %+v, disk %d", p, c.Provider.Google.DiskGB)
	}
}

func TestRefused(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ old, replacement, want string }{
		{"fleet: example ", "fleet: Example ", "fleet: need a name"},
		{"wait_for_slot: 0s", "wait_for_slot: always", "not forever"},
		{"wait_for_slot: 0s", "wait_for_slot: -1s", "wait_for_slot: need 0 or more"},
		{"app_id: 123456", "app_id: 0", "github.app_id"},
		{"private_key_file: /run/secrets/github-app.pem", "private_key: abc", "private_key"},
		{"project: my-ci-project", "project: ''", "provider.google.project"},
		{"image: projects/my-ci-project/global/images/family/runner-fleet", "image: ubuntu", "provider.google.image"},
		{"max_vms: 8", "max_vms: 0", "limits.max_vms"},
		{"max_vm_hours_per_day: 100 ", "# ", "limits.max_vm_hours_per_day"},
		{"slots: 2", "slots: 0", "profiles.fleet.slots"},
		{`listen: ":8080"`, `listen: "8080"`, "status.listen"},
		{`listen: ":8080"`, "listen: \":8080\"\n  prometheus: { url: \"prometheus:9090\" }", "status.prometheus.url"},
		{`listen: ":8080"`, "listen: \":8080\"\n  prometheus: { url: \"http://a:b@prometheus:9090\" }", "status.prometheus.url"},
		{`listen: ":8080"`, "listen: \":8080\"\n  prometheus: { url: \"http://prometheus:9090\", selector: \"{job='a'}\" }", "status.prometheus.selector"},
		{"job_memory: 6g", "job_memory: 6", "not a size"},
		{"job_memory: 6g", "job_memory: 100m", "profiles.fleet.job_memory"},
		{"# docker_memory: 4g", "docker_memory: 6g", "profiles.fleet.docker_memory"},
		{"# docker_memory: 4g", "docker_memory: 1m", "profiles.fleet.docker_memory"},
		{"idle_timeout: 5m", "idle_timeout: 5", "not a duration"},
		{"idle_timeout: 5m", "idle_timeout: -5m", "profiles.fleet.idle_timeout"},
		{"max_age: 12h", "max_age: 1000h", "profiles.fleet.max_age"},
		{"zone: europe-west1-c", "zone: europe-west1", "profiles.fleet.vms[0][1].zone"},
		{"name: example/app", "name: app", "repositories[0].name"},
		{"name: example/api", "name: Example/App", "repositories[1].name: Example/App is there twice"},
		{"profiles: [fleet]", "profiles: [other]", `no profile "other"`},
		{"profiles: [fleet]", "profiles: [fleet, fleet]", "twice"},
		{"slots: 1", "slots: 33", "profiles.fleet-release.slots"},
		{"max_retries: 3", "max_retries: -1", "profiles.fleet.max_retries"},
	} {
		text := strings.Replace(string(b), test.old, test.replacement, 1)
		if text == string(b) {
			t.Fatalf("%q is not in the example", test.old)
		}
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: want an error with %q, got %v", test.replacement, test.want, err)
		}
	}
}

func TestReportsEverythingAtOnce(t *testing.T) {
	_, err := Parse([]byte("fleet: example\n"))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"github.app_id", "provider: need at least one", "limits.max_vms", "profiles", "repositories"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing in:\n%v", want, err)
		}
	}
}

func TestElsewhere(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Parse(b); err != nil || c.Elsewhere != nil {
		t.Errorf("nobody should look without the setting: %v", err)
	}
	for text, want := range map[string]string{
		"{}": "",
		`{ places: [ { name: Example, labels: ["example-*"], prices: { "example-*": 0.001 } }, { name: GitHub } ] }`: "",
		`{ repositories: ["example/*", other-example/tool.x], github: { app_id: 7, private_key_file: /key } }`:       "",
		`{ repositories: ["*"] }`:                      "repositories[0]: need",
		`{ repositories: ["example/a*"] }`:             "repositories[0]: need",
		`{ repositories: ["example/*", "Example/*"] }`: "repositories[1]: Example/* is there twice",
		"{ github: { app_id: 7 } }":                    "elsewhere.github.private_key_file: missing",
		"{ github: { private_key_file: /key } }":       "elsewhere.github.app_id: missing",
		"{ max_calls_per_hour: 5000 }":                 "max_calls_per_hour: need",
		"{ places: [ { name: Example } ] }":            "places[0].labels: missing",
		`{ places: [ { name: Workshop, runners: ["bench-*"], prices: { "*": 0 }, icon: "🛠️" }, { name: Lab, runners: [lab], icon: LB } ] }`: "",
		`{ places: [ { name: Workshop, runners: ["a["] } ] }`:                      "places[0].runners",
		"{ places: [ { name: Workshop, runners: [a], icon: abc } ] }":              "places[0].icon: need",
		"{ places: [ { name: Workshop, runners: [a], icon: a, icon_file: /a } ] }": "places[0]: need icon or",
		"{ places: [ { name: Fleet, labels: [a] } ] }":                             "places[0].name",
		"{ places: [ { name: GitHub }, { name: github } ] }":                       "places[1].name",
		`{ places: [ { name: GitHub, labels: ["a["] } ] }`:                         "places[0].labels",
		"{ places: [ { name: GitHub, prices: { a: -1 } } ] }":                      "places[0].prices.a",
	} {
		c, err := Parse([]byte(string(b) + "\nelsewhere: " + text))
		if want == "" && (err != nil || c.Elsewhere.MaxCallsPerHour != 1000) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: want %q, got %v", text, want, err)
		}
	}
}
