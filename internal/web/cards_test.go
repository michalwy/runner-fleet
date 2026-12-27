package web_test

import (
	"html"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// TestCards has a VM in each state.
func TestCards(t *testing.T) {
	f := fleet()
	unused := func(usd float64) *float64 { return &usd }
	verda := status.Machine{Cloud: "verda", Type: "CPU-SAMPLE.8V.32G", Zone: "FIN-01", Spot: true}
	google := status.Machine{Cloud: "google", Type: "n4d-standard-8", Zone: "europe-west1-b", Spot: true}
	aws := status.Machine{Cloud: "aws", Type: "m7a.2xlarge", Zone: "eu-central-1a"}
	job := func(name, repository string, started time.Duration) status.Runner {
		return status.Runner{Repository: repository, Busy: true, Job: name, Started: now.Add(-started), URL: "https://github.com/example/app/actions/runs/1"}
	}
	f.Profiles = []status.Profile{{Name: "fleet"}, {Name: "fleet-large"}}
	f.VMs = []status.VM{
		{Name: "ci-1a2b3c01", Profile: "fleet", Variant: "cheap", Machine: google, State: status.Ready, Created: now.Add(-52 * time.Minute), Slots: 4, Cost: 0.09, Unused: unused(0.011), Choice: "the lowest cost",
			Runners: []status.Runner{job("test (1/4)", "example/app", 4*time.Minute), job("lint", "example/app", time.Minute), job("build / image (linux/amd64)", "example/shop", 3*time.Minute)}},
		{Name: "ci-1a2b3c02", Profile: "fleet", Variant: "cheap", Machine: aws, State: status.Ready, Created: now.Add(-31 * time.Minute), IdleSince: now.Add(-80 * time.Second), Slots: 2, Cost: 0.054, Unused: unused(0.02)},
		{Name: "ci-1a2b3c03", Profile: "fleet", Variant: "cheap", Machine: google, State: status.Starting, Created: now.Add(-25 * time.Second), Slots: 4, Cost: 0.0008, Unused: unused(0.0008)},
		{Name: "ci-1a2b3c04", Profile: "fleet", Variant: "fast", Machine: google, State: status.Ready, Created: now.Add(-3 * time.Hour), Slots: 2, Cost: 0.31, Unused: unused(0.05), Drained: "variant cheap is active",
			Runners: []status.Runner{job("e2e / checkout with a saved card (chromium)", "example/shop", 9*time.Minute)}},
		{Name: "ci-1a2b3c05", Profile: "fleet", Variant: "cheap", Machine: aws, State: status.Deleting, Created: now.Add(-42 * time.Minute), Slots: 2, Cost: 0.06, Unused: unused(0.03), Reason: "no job for 2m0s", Since: now.Add(-12 * time.Second), Ordered: true},
		{Name: "ci-1a2b3c06", Profile: "fleet-large", Machine: verda, State: status.Starting, Created: now.Add(-69 * time.Second), Slots: 1, Cost: 0.001, Unused: unused(0.001)},
		{Name: "ci-1a2b3c07", Profile: "fleet-large", Machine: verda, State: status.Ready, Created: now.Add(-14 * time.Minute), Slots: 1, Cost: 0.012, Runners: []status.Runner{job("migrations", "example/app", 11*time.Minute)}},
	}
	_, page := get(t, newServer(func() status.Fleet { return f }), "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/vms.html", []byte(page), 0o600)
	}
	_, page, _ = strings.Cut(page, `id="vms"`)
	cards := strings.Split(page, "<article>")[1:]
	if len(cards) != len(f.VMs) {
		t.Fatalf("%d cards", len(cards))
	}
	tags := regexp.MustCompile(`<[^>]*>|\s+`)
	of := map[string]string{}
	for _, card := range cards {
		card, _, _ = strings.Cut(card, "</article>")
		text := strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(card, " "))), " ")
		of[text[strings.LastIndex(text, " ")+1:]] = text
	}
	for name, want := range map[string]string{
		"ci-1a2b3c01": "Google Cloud n4d-standard-8 working , 3 of 4 slots in use Spot, europe-west1-b, cheap test (1/4) app lint app build / image (linux/amd64) shop 52m00s old $0.090, 12 % unused ci-1a2b3c01",
		"ci-1a2b3c02": "AWS m7a.2xlarge idle , 0 of 2 slots in use On demand, eu-central-1a, cheap No job for 1m20s 31m00s old $0.054, 37 % unused ci-1a2b3c02",
		"ci-1a2b3c03": "Google Cloud n4d-standard-8 starting , 0 of 4 slots in use Spot, europe-west1-b, cheap 25s old <$0.001 ci-1a2b3c03", // nothing about unused
		"ci-1a2b3c05": "AWS m7a.2xlarge deleting , 0 of 2 slots in use On demand, eu-central-1a, cheap Deleting for 12s : no job for 2m 42m00s old $0.060, 50 % unused ci-1a2b3c05",
		"ci-1a2b3c07": "Verda CPU-SAMPLE.8V.32G working , 1 of 1 slots in use Spot, FIN-01 migrations app 14m00s old $0.012 ci-1a2b3c07",
	} {
		if of[name] != want {
			t.Errorf("%q\nwant %q", of[name], want)
		}
	}
	if !strings.Contains(page, `<b title="Chosen for this: the lowest cost">`) {
		t.Error("the page does not say why a machine was chosen")
	}
}
