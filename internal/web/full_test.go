package web_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

// full is a fleet at its limit: three repositories, eight VMs, a day of history and a long log.
func full() (status.Fleet, *status.Log) {
	f := busyDay(26)
	spot := status.Machine{Cloud: "google", Type: "n4d-standard-8", Zone: "europe-west1-b", Spot: true}
	other := status.Machine{Cloud: "google", Type: "e2-standard-8", Zone: "europe-west1-c", Spot: true}
	f.MaxVMs, f.MaxVMHours, f.VMHours = 8, 40, 31.4
	f.Profiles = []status.Profile{{
		Name: "fleet", IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, Active: "cheap", Default: "cheap",
		Variants: []status.Variant{
			{Name: "cheap", Sharing: status.Sharing{Slots: 4, JobMemory: 7 << 30, DockerMemory: 4 << 30}, VMHours: 27.1, Candidates: []status.Candidate{
				{Tier: 1, Machine: other}, {Tier: 1, Machine: spot, AloneUntil: now.Add(4 * time.Minute), Reason: "ZONE_RESOURCE_POOL_EXHAUSTED"},
				{Tier: 2, Machine: status.Machine{Cloud: "google", Type: "e2-standard-16", Zone: "europe-west1-d"}, Own: &status.Sharing{Slots: 9, JobMemory: 6 << 30}},
			}},
			{Name: "fast", ChooseBy: "time", Similar: 0.1, MaxPrice: 0.5, Sharing: status.Sharing{Slots: 4, JobMemory: 7 << 30, DockerMemory: 4 << 30}, VMHours: 4.3, Candidates: []status.Candidate{
				{Tier: 1, Machine: spot, Price: 0.1034, PriceFrom: now, JobTime: 0.75, Cost: 0.0194},
				{Tier: 2, Machine: status.Machine{Cloud: "google", Type: "n4d-standard-8", Zone: "europe-west1-c"}, Price: 0.41, JobTime: 0.75, Cost: 0.0769},
			}},
		},
	}}
	f.SoftMaxVMs, f.SoftMaxWait = 6, 15*time.Minute
	f.Profiles[0].Variants[0].SoftMaxVMs, f.Profiles[0].Variants[0].SoftMaxWait = 6, 15*time.Minute
	f.Profiles[0].WaitForSlot = 10 * time.Minute
	f.Settings = []status.Setting{{Name: "profiles.fleet.idle_timeout", Value: "5m", Configuration: "2m"}}
	f.Queues = nil
	for i, name := range []string{"example/app", "example/shop-frontend", "example/release-tools"} {
		f.Queues = append(f.Queues, status.Queue{
			Repository: name, Profile: "fleet", Listening: true, Waiting: []int{5, 2, 0}[i], Running: []int{13, 7, 2}[i], Answered: now,
			Totals: status.Totals{Finished: map[string]int{"succeeded": 212 / (i + 1), "failed": 9 - 3*i, "canceled": 4}, Lost: 1 - min(i, 1)},
		})
	}
	jobs := []string{
		"test (1/4)", "test (2/4)", "test (3/4)", "test (4/4)", "lint", "build / image (linux/amd64)", "e2e / checkout with a saved card (chromium)",
		"e2e / checkout with a saved card (firefox)", "typecheck", "unit tests", "migrations", "",
	}
	log := status.NewLog(slog.DiscardHandler)
	l := slog.New(log)
	f.VMs = nil
	n := 0
	for i := range 8 {
		v := status.VM{
			Name: fmt.Sprintf("example-fleet-%06x", 0x3fa9c1+i*0x1b7d3), Profile: "fleet", Variant: "cheap", Machine: other, State: status.Ready, Slots: 4,
			Created: now.Add(-time.Duration(190-24*i) * time.Minute),
		}
		busy := []int{4, 4, 4, 4, 3, 3, 0, 0}[i]
		switch i {
		case 0:
			v.Variant, v.Machine, v.Drained = "fast", spot, "variant cheap is active"
			v.Price, v.JobTime, v.ChosenBy, v.Choice = 0.1012, 0.75, "time", "the shortest time: 0.1012 USD an hour x job time 0.75 / 4 jobs = 0.0190"
		case 6:
			v.State, v.Reason, v.Since, v.Ordered = status.Deleting, "no job for 5m0s", now.Add(-40*time.Second), true
		case 7:
			v.State, v.Created = status.Starting, now.Add(-25*time.Second)
		case 5:
			v.State, v.Reason, v.Since = status.Broken, "the cloud takes it back", now.Add(-12*time.Second)
		}
		l.Info("create VM", "vm", v.Name, "profile", v.Profile, "variant", v.Variant, "type", v.Type, "zone", v.Zone, "spot", v.Spot, "reason", "5 jobs without a runner, 0 free slots")
		l.Info("VM ready", "vm", v.Name, "after", "41s")
		for j := range busy {
			repo := f.Queues[[]int{0, 0, 1, 0, 1, 0, 2}[n%7]].Repository
			r := status.Runner{
				Name: fmt.Sprintf("%s-%d", v.Name, j+1), Repository: repo, Started: now.Add(-time.Duration(1+n) * time.Minute), Busy: true,
				Job: jobs[n%len(jobs)], URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, 1000+n),
			}
			l.Info("start runner", "vm", v.Name, "repository", repo, "runner", r.Name, "reason", "a job waits")
			l.Info("job started", "vm", v.Name, "repository", repo, "runner", r.Name)
			v.Runners = append(v.Runners, r)
			f.Current = append(f.Current, status.Current{
				Name: r.Job, Repository: repo, Profile: "fleet", Runner: r.Name, Cloud: "google", URL: r.URL, Started: r.Started, Waited: time.Duration(40+n) * time.Second,
			})
			n++
		}
		if i == 4 {
			v.Runners = append(v.Runners, status.Runner{Name: v.Name + "-4", Repository: "example/app", Started: now.Add(-20 * time.Second)})
		}
		f.VMs = append(f.VMs, v)
	}
	for i := range 7 { // and two more whose names are not known
		waits := status.Current{Name: jobs[i], Repository: "example/app", Profile: "fleet", Queued: now.Add(-time.Duration(15+20*i) * time.Second), URL: "https://github.com/example/app/actions/runs/1100"}
		f.Current = slices.Insert(f.Current, i, waits)
	}
	f.Queues[0].Held = 2
	for i := range 230 {
		ago := time.Duration(i*i*27/1000+3*i) * time.Minute * 24 / 36
		if ago >= 24*time.Hour {
			break
		}
		repo := f.Queues[[]int{0, 0, 1, 0, 1, 0, 2}[i%7]].Repository
		j := status.Job{
			Name: jobs[(i*5)%len(jobs)], Repository: repo, Profile: "fleet", Runner: fmt.Sprintf("example-fleet-%08x-%04x", 0x3fa9c1b7+i/4, i), Result: "succeeded", Cloud: "google",
			URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, 900-i/3), Ended: now.Add(-ago - 20*time.Second),
			Waited: time.Duration(6+i*37%90) * time.Second, Ran: time.Duration(50+i*i*13%1100) * time.Second,
		}
		switch {
		case i%41 == 4:
			j.Result, j.Lost, j.Repeated = "failed", true, true
		case i%17 == 2:
			j.Result = "failed"
		case i%23 == 7:
			j.Result, j.Ran = "canceled", 0
		}
		f.Ended = append(f.Ended, j)
	}
	for i := range f.Queues {
		var own []status.Job
		for _, j := range f.Ended {
			if j.Repository == f.Queues[i].Repository {
				own = append(own, j)
			}
		}
		f.Queues[i].Day = status.CountJobs(own)
	}
	f.EndedFrom = now.Add(-24 * time.Hour)
	l.Warn("this kind of VM is left alone", "profile", "fleet", "variant", "cheap", "type", spot.Type, "zone", spot.Zone, "spot", true, "for", "5m0s", "reason", "ZONE_RESOURCE_POOL_EXHAUSTED")
	l.Info("job finished", "repository", "example/app", "runner", f.VMs[2].Name+"-4", "job", "test (2/4)", "result", "succeeded")
	return f, log
}

// elsewhere adds jobs outside the fleet.
func elsewhere(f status.Fleet) status.Fleet {
	e := &status.Elsewhere{Priced: true, Current: []status.Current{
		{Name: "docs / build", Repository: "example/app", Queued: now.Add(-8 * time.Second), Place: "Ubicloud", Machine: "ubicloud-standard-2"},
		{Name: "dependency review", Repository: "example/app", Queued: now.Add(-24 * time.Second), Started: now.Add(-20 * time.Second), Waited: 4 * time.Second, Place: "GitHub", Machine: "ubuntu-24.04", Runner: "GitHub Actions 1", Cost: 0.006},
		{Name: "route / route", Repository: "example/app", Queued: now.Add(-6 * time.Second), Place: "Route", Machine: "example-route"},
	}}
	for i := range 40 {
		e.Ended = append(e.Ended, status.Job{ID: int64(i), Name: "storybook", Repository: []string{"example/app", "example/shop-frontend"}[i%2], Place: []string{"Ubicloud", "GitHub", "Other"}[i%3],
			Result: []string{"succeeded", "failed"}[min(1, i%9/8)], Ended: now.Add(-time.Duration(10+30*i) * time.Minute), Waited: 9 * time.Second, Ran: 3 * time.Minute, Cost: 0.004, URL: "https://github.com/example/app/actions/runs/7",
			Trigger: []status.Trigger{{Event: "push", Branch: "main"}, {Event: "pull_request", Branch: "fix-the-login", PR: 128}, {Event: "schedule", Branch: "main"}, {Event: "push", Branch: "a-branch-with-a-long-name"}, {Event: "workflow_dispatch", Branch: "main"}, {Event: "pull_request", Branch: "fix"}}[i%6]})
	}
	f.Elsewhere = e
	return f
}

func TestElsewhere(t *testing.T) {
	f, log := full()
	h := web.New(func() status.Fleet { return f }, log, "test")
	_, without := get(t, h, "/")
	if strings.Contains(without, "lsewhere") || strings.Contains(without, "Which jobs") {
		t.Error("the page mentions jobs elsewhere although nobody looks")
	}
	_, before := get(t, h, "/metrics")
	f = elsewhere(f)
	f.Elsewhere.Calls = []status.Calls{{Repository: "example/app", Changed: 7, Same: 50, Left: 4321, Until: now}, {Repository: "example/shop"}}
	f.Elsewhere.Left = []status.Left{{Owner: "example", Calls: 4900, Until: now}}
	calls := ""
	_, metrics := get(t, h, "/metrics")
	metrics = regexp.MustCompile(`(?m)^.*runner_fleet_(elsewhere_calls_total|github_calls_left|github_fleet_calls_left).*\n`).ReplaceAllStringFunc(metrics, func(line string) string {
		if line[0] != '#' {
			calls += line
		}
		return ""
	})
	if metrics != before {
		t.Error("jobs elsewhere are in the metrics of the fleet")
	}
	if want := `runner_fleet_elsewhere_calls_total{repository="example/app",answer="changed"} 7
runner_fleet_elsewhere_calls_total{repository="example/app",answer="same"} 50
runner_fleet_elsewhere_calls_total{repository="example/shop",answer="changed"} 0
runner_fleet_elsewhere_calls_total{repository="example/shop",answer="same"} 0
runner_fleet_github_calls_left{repository="example/app"} 4321
runner_fleet_github_fleet_calls_left{owner="example"} 4900
`; calls != want {
		t.Errorf("the metrics of the calls are\n%s", calls)
	}
	_, fleet := get(t, h, "/?last=6h&jobs=fleet")
	_, all := get(t, h, "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/elsewhere.html", []byte(all), 0o600)
	}
	if strings.Contains(fleet, "storybook") || !strings.Contains(fleet, `<a href="?last=6h">All</a>`) || !strings.Contains(fleet, `href="?jobs=fleet&amp;last=24h"`) || !strings.Contains(fleet, `<a href="jobs?jobs=fleet&amp;last=6h">`) {
		t.Error("the choice of the fleet has only its jobs, and stays in the links")
	}
	for _, want := range []string{
		"storybook", `<a href="./" aria-current="true">All</a><a href="?jobs=fleet">Fleet</a>`, `<a href="?last=6h">6h</a>`, `<a href="jobs">All jobs</a>`, "Elsewhere, 24 hours", `<td class="n now-n">1</td><td class="n">20</td>`, `role="img" aria-label="Ubicloud"`,
		"Not in the list: 2 that wait and whose names GitHub has not said yet.",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	figures := func(page string) string {
		return page[strings.Index(page, ` id="figures"`):strings.Index(page, `<div class="pair now"`)]
	}
	if figures(all) != figures(without) {
		t.Error("jobs elsewhere are in the figures of the fleet")
	}
	for path, n := range map[string]int{"/jobs": 40, "/jobs?jobs=all": 40, "/jobs?jobs=fleet": 0} { // the second one is an address of version 0.0.179
		if _, page := get(t, h, path); strings.Count(page, "storybook</a>") != n {
			t.Errorf("%s has not %d jobs elsewhere", path, n)
		}
	}
	if strings.Contains(all, "Others (") {
		t.Error("a line for repositories that nobody wants to see")
	}
	f.Elsewhere.Watched = []string{"example/docs", "example/tools"}
	f.Elsewhere.Ended = append(f.Elsewhere.Ended, status.Job{ID: 77, Name: "spelling", Repository: "example/docs", Place: "GitHub", Machine: "ubuntu-24.04", Runner: "GitHub Actions 7", Result: "failed", Ended: now.Add(-time.Minute), Ran: time.Minute, Cost: 0.006})
	_, watched := get(t, h, "/")
	if !strings.Contains(watched, `<td title="They cannot use the fleet: example/docs, example/tools">Others (2)</td><td colspan="10"></td><td class="n now-n"><span class="zero">0</span></td><td class="n">1</td><td class="n">1</td><td class="n">$0.006</td>`) ||
		!strings.Contains(watched, "spelling") {
		t.Error("the repositories that cannot use the fleet are missing")
	}
	if figures(watched) != figures(without) {
		t.Error("their jobs are in the figures of the fleet")
	}
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/watched.html", []byte(watched), 0o600)
	}
	run := func(id int, repository, workflow string) status.Run {
		return status.Run{Workflow: workflow, Repository: repository, URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repository, id), Trigger: status.Trigger{Event: "workflow_dispatch", Branch: "main"}, Since: now.Add(-11 * time.Minute)}
	}
	f.Elsewhere.Jobless = []status.Run{run(2000, "example/app", "Nightly images"), run(2001, "example/docs", "Spelling"), run(1100, "example/app", "Known already")}
	_, late := get(t, h, "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/jobless.html", []byte(late), 0o600)
	}
	if strings.Count(late, "</i> no jobs yet</span>") != 2 || !strings.Contains(late, `<a href="https://github.com/example/app/actions/runs/2000" target="_blank" rel="noopener">Nightly images</a>`) || !strings.Contains(untimed(late), `<td class="n">11m</td>`) || strings.Contains(late, "Known already") {
		t.Error("the page should have the two workflow runs of which no job is known")
	}
	if figures(late) != figures(without) {
		t.Error("workflow runs without jobs are in the figures of the fleet")
	}
	for path, n := range map[string]int{"/?jobs=fleet": 1, "/jobs": 2, "/jobs?state=waiting": 2, "/jobs?state=running": 0} {
		if _, page := get(t, h, path); strings.Count(page, "</i> no jobs yet</span>") != n {
			t.Errorf("%s has not %d workflow runs without jobs", path, n)
		}
	}
	f.Elsewhere.Ended[0].Included, f.Elsewhere.Ended[0].Cost, f.Elsewhere.Ended[0].Saved = true, 0, 0.004
	f.Elsewhere.Current[1].Included, f.Elsewhere.Current[1].Cost, f.Elsewhere.Current[1].Saved = true, 0, 0.006
	_, saved := get(t, h, "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/saved.html", []byte(saved), 0o600)
	}
	for _, want := range []string{
		`title="Free minutes of Ubicloud. Without them it would have cost $0.004">free</span>`, `title="Free minutes of GitHub. Without them it would cost $0.006">free</span>`,
		"$0.004 saved <small>by free minutes</small>", "$0.006 saved <small>by free minutes</small>", `<td colspan="4" class="n">$0.010 saved</td>`,
	} {
		if !strings.Contains(saved, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	f.Elsewhere.Problem, f.Elsewhere.Unread = "GitHub refused to answer", 3
	if _, page := get(t, h, "/"); !strings.Contains(page, "of 3 workflow runs that are still to be read, news from outside the fleet, because GitHub refused to answer.") {
		t.Error("the page does not say what is missing")
	}
}

func TestFullPage(t *testing.T) {
	f, log := full()
	h := web.New(func() status.Fleet { return f }, log, "test")
	code, page := get(t, h, "/")
	if code != 200 {
		t.Fatalf("status %d: %s", code, page)
	}
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/full.html", []byte(page), 0o600)
		_, all := get(t, h, "/jobs")
		_ = os.WriteFile(dir+"/jobs.html", []byte(all), 0o600)
		h := newServer(func() status.Fleet { return f })
		h.Switch = func(context.Context, string, string, time.Time) error { return nil }
		_, form := get(t, signedIn(t, h), "/switch?profile=fleet")
		_ = os.WriteFile(dir+"/switch.html", []byte(form), 0o600)
	}
	for mood, n := range map[string]int{"working": 4, "finishing": 1, "deleting": 1, "starting": 1, "broken": 1, "idle": 0} {
		if got := strings.Count(page, `<span class="state `+mood+`"`); got != n {
			t.Errorf("%d VMs are %s, want %d", got, mood, n)
		}
	}
	if strings.Contains(page, `<h3 class="of">`) {
		t.Error("the only profile needs no heading above its VMs")
	}
	if n := strings.Count(page, `<i class="full"></i>`); n != 22 || strings.Count(page, "<i></i>") != 8*4-22 || !strings.Contains(page, `title="3 of 4 slots in use"`) {
		t.Errorf("%d slots are full, want 22 of 32", n)
	}
	if n := strings.Count(page, "/actions/runs/"); n != 22+100 {
		t.Errorf("%d links to runs, want one for each of the 22 running jobs and 100 in the list", n)
	}
	for _, want := range []string{
		"Deleting for 40s: no job for 5m</p>", "until the cloud confirms that it is gone", "Broken for 12s: the cloud takes it back</p>",
		`<small title="example/shop-frontend">shop-frontend</small>`, "✗ failed</span><small>, VM lost, repeated",
		`<h2>Queue depth</h2><p>9 <small>oldest 2m15s</small></p>`, "<h3>Queue depth: jobs that wait</h3>",
		`<i class="waits"></i> waiting</span>`, "<td>15s ago</td>", "<td>58m20s ago</td>", "<td>10:59</td>", "<th>When (UTC)</th>", `<i class="works"></i> running</span>`, "Not in the list: 2 that wait and whose names GitHub has not said yet.", `<td class="n now-n">7</td>`,
	} {
		if !strings.Contains(untimed(page), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if n := strings.Count(page, " data-exact "); n != 7+22+2 || !strings.Contains(page, `<td class="n"><time datetime="2026-12-01T11:59:45.000Z" data-exact title="since Tue 1 Dec, 11:59:45 UTC">15s</time></td><td class="n">–</td>`) {
		t.Errorf("%d times of jobs count on, want those of the 7 that wait, the 22 that run and twice the oldest in the queue", n)
	}
	pinned := page[strings.Index(page, `<aside class="pinned"`):strings.Index(page, "</aside>")]
	for _, want := range []string{"<span>Queue</span><b>9</b> <small>oldest 2m15s</small>", "<span>Running</span><b>22</b>", "<span>VMs</span><b>8</b> <small>of 8</small>", `<b class="good">●</b>`} {
		if !strings.Contains(untimed(pinned), want) {
			t.Errorf("the bar lacks %q", want)
		}
	}
	for _, link := range regexp.MustCompile(`href="#([^"]+)"`).FindAllStringSubmatch(pinned, -1) {
		if !strings.Contains(page, `id="`+link[1]+`"`) {
			t.Errorf("the bar leads to %q, which is not on the page", link[1])
		}
	}
	if strings.Contains(page, "Warnings and errors before") || strings.Count(page, "<td>create VM") != 2 {
		t.Error("the page has more of the log than the last lines")
	}
	if n := strings.Count(page, `target="_blank"`); n != 22+100 {
		t.Errorf("%d links open a new tab, want all to GitHub and no other", n)
	}
	if n := strings.Count(page, `<use href="#google"/>`); n != 8+5+93 || strings.Count(page, `<symbol id="google"`) != 1 {
		t.Errorf("%d icons of the cloud, want one for each VM, each candidate and each job in the list that has or had a runner", n)
	}
	if n := strings.Count(page, "<figure>"); n != 7 || strings.Contains(page, "▲ Complete only") {
		t.Errorf("%d charts, or a note about missing jobs", n)
	}
	if code, all := get(t, h, "/jobs"); code != 200 || strings.Count(all, "/actions/runs/") != len(f.Ended)+7+22 {
		t.Errorf("status %d, %d jobs, %d of them ended", code, strings.Count(all, "/actions/runs/"), len(f.Ended))
	} else if !strings.Contains(untimed(all), "<td>30 Nov, ") {
		t.Error("the time of a job of yesterday lacks the date")
	}
	if jobs, vms := strings.Index(page, `id="jobs"`), strings.Index(page, `id="vms"`); jobs < 0 || vms < jobs { // the script keeps their scroll position
		t.Error("the jobs and then the VMs should be in blocks that scroll")
	}
	current := f.Current
	for range 60 {
		f.Current = append(f.Current, status.Current{Name: "more", Queued: now.Add(-time.Minute)}, status.Current{Name: "more", Started: now.Add(-time.Minute)})
	}
	if _, page := get(t, h, "/"); !strings.Contains(page, "Not in the list: 37 that wait, 32 that run.") {
		t.Error("the page does not say that the list is not complete")
	}
	f.Current = current
	f.VMs[0].Cloud = "other"
	if _, page := get(t, h, "/"); !strings.Contains(page, `<small>other</small> n4d-standard-8`) {
		t.Error("the page does not name a cloud without an icon")
	}
	f.EndedFrom, f.EndedProblem = now.Add(-time.Hour), "GitHub is being asked for the earlier ones"
	if _, page := get(t, h, "/"); !strings.Contains(page, "Complete only since Tue 11:00 UTC. GitHub is being asked for the earlier ones.") {
		t.Error("the page does not say that jobs are missing")
	}
	if code, all := get(t, h, "/log"); code != 200 || strings.Count(all, "<td>create VM") != 8 {
		t.Errorf("status %d, %d VMs in the whole log", code, strings.Count(all, "<td>create VM"))
	}

	// An error stays on the page when other lines come after it.
	for range 20 {
		slog.New(log).Info("VM ready", "vm", "example-1a")
	}
	if _, page := get(t, h, "/"); !strings.Contains(page, "Warnings and errors before") || !strings.Contains(page, "this kind of VM is left alone") {
		t.Error("the page lacks the last warning")
	}
}
