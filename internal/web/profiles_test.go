package web_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// TestProfiles has the widest tables, in a profile with two variants, and two profiles with one, which are side by side.
func TestProfiles(t *testing.T) {
	f := fleet()
	sharing := status.Sharing{Slots: 2, JobMemory: 14 << 30, DockerMemory: 10 << 30}
	candidates := []status.Candidate{
		{Tier: 1, Machine: status.Machine{Cloud: "verda", Type: "CPU-SAMPLE.8V.32G", Zone: "FIN-01", Spot: true}, Own: &status.Sharing{Slots: 3, JobMemory: 9500 << 20, DockerMemory: 6500 << 20}},
		{Tier: 1, Machine: status.Machine{Cloud: "aws", Type: "m7a.2xlarge", Zone: "eu-central-1a"}},
		{Tier: 2, Machine: status.Machine{Cloud: "google", Type: "n2d-standard-8", Zone: "europe-southwest1-a", Spot: true}},
		{Tier: 2, Machine: status.Machine{Cloud: "google", Type: "n2d-standard-8", Zone: "europe-west4-b", Spot: true}},
	}
	for i := range candidates {
		candidates[i].Price, candidates[i].JobTime, candidates[i].Cost, candidates[i].PriceFrom = 0.1111*float64(i+1), 1.25, 0.0694*float64(i+1), time.Now()
	}
	variant := func(name, by string, c []status.Candidate) status.Variant {
		return status.Variant{Name: name, ChooseBy: by, Similar: 0.1, Sharing: sharing, SoftMaxVMs: 2, SoftMaxWait: 15 * time.Minute, Candidates: c}
	}
	f.Profiles = []status.Profile{
		{Name: "fleet", Active: "cheap", Default: "cheap", Variants: []status.Variant{variant("cheap", "cost", candidates), variant("fast", "time", candidates)}},
		{Name: "fleet-large", Variants: []status.Variant{variant("", "cost", candidates[1:])}},
		{Name: "fleet-release", Variants: []status.Variant{variant("", "cost", candidates[1:3])}},
	}
	_, page := get(t, newServer(func() status.Fleet { return f }), "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/profiles.html", []byte(page), 0o600)
	}
	if strings.Count(page, `<div class="several">`) != 1 || !strings.Contains(page, "<div>\n  <h3>fleet-large</h3>") || !strings.Contains(page, "<div>\n  <h3>fleet-release</h3>") {
		t.Error("only a profile with several variants should take the whole width")
	}
}
