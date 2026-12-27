package web_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

// What comes and goes must not move the rest of the page: every state has the same blocks, and says what is wrong within them or in the header.
func TestSteadyPage(t *testing.T) {
	f, log := full()
	f.Clouds = []status.Cloud{{Name: "aws", Answered: now}, {Name: "google", Answered: now}}
	calm := f
	calm.Current, calm.EndedProblem = nil, ""
	calm.Queues = append([]status.Queue(nil), f.Queues...)
	for i := range calm.Queues {
		calm.Queues[i].Waiting, calm.Queues[i].Held, calm.Queues[i].Running = 0, 0, 0
	}
	calm.VMs, calm.VMHours = nil, 12.3
	silent := withCosts(f)
	silent.Clouds = []status.Cloud{{Name: "aws", MaxVMs: 1, Since: now.Add(-3 * time.Minute), Problem: "no token", Effect: "Its VMs are not known, so 1 is counted for max_vms."}, {Name: "google", Answered: now}}
	silent.Costs.Clouds[1].Unpriced = 3
	silent.VMHours, silent.AssumedHours, silent.HoursProblem = 31.4, 9, "Google does not say what was before yesterday."
	silent.EndedFrom, silent.EndedProblem = now.Add(-time.Hour), "GitHub is being asked for the earlier ones"
	started := calm
	started.Ended, started.Starts, started.History, started.Active = nil, nil, nil, false
	started.EndedFrom, started.EndedProblem = now, "GitHub is being asked for the earlier ones"
	started.Starting, started.EndedAsked = true, true
	started.Queues = append([]status.Queue(nil), calm.Queues...)
	for i := range started.Queues {
		started.Queues[i].Listening, started.Queues[i].Day = false, status.Count{}
	}

	h := web.New(func() status.Fleet { return calm }, log, "test")
	if _, page := get(t, h, "/"); !strings.Contains(page, `data-every="5"`) || !strings.Contains(page, `<div class="refresh" id="refresh" hidden>`) ||
		!strings.Contains(page, `<option value="0">Off</option><option value="5">5s</option><option value="10">10s</option><option value="30">30s</option><option value="60">1m</option>`) {
		t.Error("nobody can choose how often the page is new")
	}

	block := regexp.MustCompile(`<section[^>]*>|<h2>[^<0-9]*`)
	var want string
	for _, one := range []struct {
		name  string
		fleet status.Fleet
		says  []string
	}{
		{"calm", calm, []string{`<p class="quiet why">No job waits.</p>`}},
		{"waits", f, []string{`<details id="why"><summary title="fleet: jobs waiting: 9, free slots: 0`, `">9 jobs wait, `, "<li>There are 8 VMs, and max_vms is 8.</li>"}},
		{"silent", silent, []string{
			`<a class="alarm" href="#reasons" title="Its VMs are not known, so 1 is counted for max_vms. The reason: no token">▲ No answer from aws for 3m00s</a>`,
			"<li>aws does not answer: no token.", "▲ No new VMs: the VM hours are used up</a>", `title="To the top"><b class="bad">▲</b>`, `title="Incomplete, +9.0 assumed. Google`,
		}},
		{"started", started, []string{
			"</i> Taking over</p>", "▲ no session</span>", "</i> GitHub is being asked for the jobs that ended before.", "Jobs that ended, per hour", " data-starting>",
			"</i> More jobs are being loaded from GitHub.", "</i> Not known yet: this controller has just started.",
		}},
	} {
		h := web.New(func() status.Fleet { return one.fleet }, log, "test")
		_, page := get(t, h, "/")
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/steady-"+one.name+".html", []byte(page), 0o600)
		}
		for _, text := range one.says {
			if !strings.Contains(untimed(page), text) {
				t.Errorf("%s: the page lacks %q", one.name, text)
			}
		}
		got := strings.Join(block.FindAllString(page, -1), "\n")
		if want == "" {
			want = got
		} else if got != want {
			t.Errorf("%s: other blocks than when all is calm:\n%s\nwant\n%s", one.name, got, want)
		}
		// Those who look elsewhere have the same blocks, whatever they choose.
		more := one.fleet
		more.Elsewhere = &status.Elsewhere{Problem: "GitHub refused to answer", Unread: 2}
		h = web.New(func() status.Fleet { return more }, log, "test")
		for _, path := range []string{"/", "/?jobs=fleet"} {
			if _, page := get(t, h, path); strings.Join(block.FindAllString(page, -1), "\n") != want {
				t.Errorf("%s: other blocks at %s", one.name, path)
			}
		}
	}
}
