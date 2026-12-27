package web_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// TestProfiles has the widest tables: one below the other, and settings and statistics in the same rows.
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
		candidates[i].Price, candidates[i].JobTime, candidates[i].Cost, candidates[i].PriceFrom = 0.1111*float64(i+1), 1.25, 0.0694*float64(i+1), now
	}
	// Read a while ago, not for long, from the configuration, and just now.
	candidates[0].PriceFrom, candidates[0].PriceSince = now.Add(-25*time.Minute-30*time.Second), now.Add(-30*time.Hour)
	candidates[1].PriceFrom, candidates[2].PriceFrom = now.Add(-3*time.Hour-12*time.Minute-30*time.Second), time.Time{}
	line := func(days int, usd ...float64) (l status.PriceLine) {
		for i, v := range usd {
			l.Changes = append(l.Changes, status.PriceChange{At: now.AddDate(0, 0, i*4-days), USD: v})
		}
		return l
	}
	f.Prices = map[status.Machine]status.PriceLine{
		candidates[0].Machine: line(9, 0.12, 0.1111), candidates[2].Machine: line(31, 0.3, 0.2), candidates[3].Machine: line(33, 0.3697, 0.3797, 0.4544, 0.4644, 0.4344, 0.4244),
	}
	candidates[3].PriceExtra = 0.02
	variant := func(name, by string, c []status.Candidate) status.Variant {
		return status.Variant{Name: name, ChooseBy: by, Similar: 0.1, Sharing: sharing, SoftMaxVMs: 2, SoftMaxWait: 15 * time.Minute, Candidates: c}
	}
	// In the other variant only the last one can be used now.
	fast := slices.Clone(candidates)
	fast[0].CloudFull = true
	fast[1].AloneUntil, fast[1].Reason = now.Add(4*time.Minute+20*time.Second), `no capacity: "InsufficientInstanceCapacity"`
	fast[2].TooDear, fast[2].Tier = true, 0
	fast[3].Place = 1
	f.Profiles = []status.Profile{
		{Name: "fleet", Active: "cheap", Default: "cheap", Variants: []status.Variant{variant("cheap", "cost", candidates), variant("fast", "time", fast)}},
		{Name: "fleet-large", Variants: []status.Variant{variant("", "cost", candidates[1:])}},
		{Name: "fleet-release", Variants: []status.Variant{variant("", "cost", candidates[1:3])}},
	}
	h := newServer(func() status.Fleet { return f })
	_, page := get(t, h, "/")
	if strings.Contains(page, "Last 24 hours</th>") || !strings.Contains(page, "0.0 VM hours in 24 hours") {
		t.Error("statistics without a history")
	}
	h = newServer(func() status.Fleet { return f })
	h.Past = &past{}
	_, page = get(t, h, "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/profiles.html", []byte(page), 0o600)
	}
	if n := strings.Count(page, `<table class="kinds counted priced"`); n != 3 {
		t.Errorf("%d tables with all columns", n)
	}
	for _, want := range []string{
		`<td class="n first">21</td><td class="n"><span class="bad">3</span></td><td class="n">6</td><td class="n">18.4 h</td><td class="n">212</td>`,
		`<td class="n">$2.04</td><td class="n">$0.010</td><td class="n">26 %</td>`,
		`<td class="n first">24</td><td class="n"><span class="bad">4</span></td><td class="n">20</td><td class="n">20.0 h</td><td class="n">223</td>`, // of the variant
		`data-short>25m</time>`, `. The cloud has had it since `, `data-short>now</time>`,
		`It could not be read again after that">▲ <time`, `data-short>3h</time>`,
		`<td class="n"><span class="quiet" title="The price is from the configuration">config</span></td>`,
		`<tr class="gone"><td title="Not in the configuration any more">`,
		`<td class="n">0.2222<span class="past quiet">–</span></td>`, `<td class="n">0.3333<span class="past quiet">–</span></td>`, // on demand, and of the configuration
		`data-values="||||||||||||||||||||0.1200|0.1200|0.1200|0.1200|0.1111|0.1111|0.1111|0.1111|0.1111|0.1111"><path class="line first" d="M66.7 6.9H80V13.1H100"/></svg><small>−7 %</small>`,
		`|0.4444|0.4444"><path`, `<small>&#43;11 %</small>`, ` data-steps="Mon 2 Nov|Tue 3 Nov|`, `|Tue 1 Dec" data-name="USD an hour">`,
		"Both are counted since 1 Dec, 09:00 UTC.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	_, rest, _ := strings.Cut(page, "<b>fast</b>")
	for _, want := range []string{ // in this order
		`<tr><td>1</td>`, "europe-west4-b",
		`<tr class="gone rests"><td title="On hold until 12:04:20 UTC, because a VM of this kind failed: no capacity: &#34;InsufficientInstanceCapacity&#34;"><i class="hold"></i> <time datetime="2026-12-01T12:04:20.000Z">4m20s</time></td>`, "m7a.2xlarge",
		`<tr class="gone rests"><td title="Not used now: its cloud has as many VMs as provider.verda.max_vms allows">at limit</td>`,
		`<tr class="gone rests"><td title="Not used now: its price is above max_price">too dear</td>`, "europe-southwest1-a", "</table>",
	} {
		found := false
		if _, rest, found = strings.Cut(rest, want); !found {
			t.Fatalf("the table of the variant lacks %q, or has it in another place", want)
		}
	}
	h = newServer(func() status.Fleet { return f })
	h.Past = &past{err: errors.New("down")}
	if _, page = get(t, h, "/"); !strings.Contains(page, "The database does not answer, so nothing is known") || strings.Count(page, "Last 24 hours</th>") != 3 {
		t.Error("without the database the page should have the same columns")
	}
}
