package web_test

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func TestFlowOfJobs(t *testing.T) {
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	run := func(id int) string { return fmt.Sprintf("https://github.com/example/app/actions/runs/%d", id) }
	at := func(name string, id int, place, label string, ended int) status.Job {
		return status.Job{Name: name, Repository: "example/app", URL: run(id), Place: place, Machine: label, Result: "succeeded", Ended: ago(ended), Ran: time.Minute, Waited: time.Second}
	}
	in := func(name string, id int, ended int) status.Job {
		j := at(name, id, "", "", ended)
		j.Profile = "fleet"
		return j
	}
	const ubuntu = "ubuntu-24.04"
	f := routed(status.Fleet{
		Name: "example", Now: now, Active: true, Profiles: []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}}, Queues: []status.Queue{{Repository: "example/app", Profile: "fleet"}},
		Current: []status.Current{{Name: "waits", Repository: "example/app", Profile: "fleet", URL: run(1), Queued: ago(1)}},
		Ended:   []status.Job{in("Publish it", 1, 5), in("not asked", 9, 5), in("again", 5, 40), in("again", 5, 10)},
		Elsewhere: &status.Elsewhere{
			Current: []status.Current{{Name: "Unit tests", Repository: "example/app", URL: run(1), Queued: ago(3), Started: ago(2), Waited: time.Minute, Place: "GitHub", Machine: ubuntu}},
			Ended: []status.Job{
				at("other label", 1, "GitHub", "ubuntu-latest", 6), at("Integration tests (1)", 2, "GitHub", ubuntu, 7), at("one too many", 2, "GitHub", ubuntu, 7), at("build / image", 2, "GitHub", ubuntu, 7),
				at("Lint", 3, "GitHub", ubuntu, 8), at("static one", 3, "GitHub", ubuntu, 8),
				at("odd name", 4, "GitHub", ubuntu, 9), at("End-to-end tests", 6, "GitHub", ubuntu, 9), at("the other one", 6, "GitHub", ubuntu, 9),
			},
		},
	})
	sent := func(name, kind, place, label string, jobs int) status.Sent {
		return status.Sent{Name: name, Kind: kind, Place: place, Fleet: place == "fleet", Label: label, Jobs: jobs}
	}
	f.Route.Answers = []status.Answer{
		{URL: run(5), At: ago(45), Jobs: []status.Sent{sent("x", "gone", "fleet", "fleet", 1)}},
		{URL: run(1), At: ago(30), Jobs: []status.Sent{sent("unit", "test", "GitHub", ubuntu, 1), sent("publish", "release", "fleet", "fleet", 2)}},
		{URL: run(2), At: ago(30), Jobs: []status.Sent{sent("integration-tests", "test", "GitHub", ubuntu, 2), sent("build", "build", "GitHub", ubuntu, 1)}},
		{URL: run(3), At: ago(30), Jobs: []status.Sent{sent("lint", "test", "GitHub", ubuntu, 1)}},
		{URL: run(4), At: ago(30), Jobs: []status.Sent{sent("a", "test", "GitHub", ubuntu, 1), sent("b", "build", "GitHub", ubuntu, 1)}},
		{URL: run(6), At: ago(30), Jobs: []status.Sent{sent("end_to_end-tests", "test", "GitHub", ubuntu, 1), sent("b", "build", "GitHub", ubuntu, 1)}},
		{URL: run(5), At: ago(20), Jobs: []status.Sent{sent("x", "release", "fleet", "fleet", 1)}}, // all of its jobs were repeated
	}
	h := newServer(func() status.Fleet { return f })
	_, page := get(t, h, "/jobs")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/flow.html", []byte(page), 0o600)
	}
	got := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)<td class="name" title="example/app / ([^"]*)".*?<td class="flow-of" title="([^"]*)"[^>]*>([^<]*)</td>`).FindAllStringSubmatch(page, -1) {
		got[m[1]] += m[3] + "|"
		if want := map[string]string{"Publish it": "release: GitHub, then fleet", "odd name": "build: GitHub, then Ubicloud, then fleet; test: GitHub, then Ubicloud, then fleet. To know which one, give its line in the input jobs the name that the job has at GitHub"}[m[1]]; want != "" && m[2] != want {
			t.Errorf("%s has the hint %q, want %q", m[1], m[2], want)
		}
	}
	for name, want := range map[string]string{
		"waits": "release|", "Publish it": "release|", "not asked": "–|", "Unit tests": "test|", "other label": "–|",
		"Integration tests (1)": "test|", "build / image": "build|", "one too many": "–|", "odd name": "build or test|",
		"End-to-end tests": "test|", "the other one": "build|", // what is left

		"Lint": "test|", "static one": "–|", // only one job was sent there, and it is the other one
		"again": "release|gone|",
	} {
		if got[name] != want {
			t.Errorf("%s has the flow %q, want %q", name, got[name], want)
		}
	}
	for _, want := range []string{
		`<div class="flow" data-kinds="build, test"><h3></h3><ol><li><ul><li data-place="GitHub">`, `<li data-place="profile fleet"><b>fleet</b></li>`, // for the script
		`title="release: GitHub, then fleet" data-kinds="release" data-place="profile fleet">release</td>`, `data-kinds="build, test" data-place="GitHub" data-note="To know which one`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Count(page, `id="ways"`) != 1 || strings.Count(page, "data-place=") != 5+11 {
		t.Errorf("%d places, want those of the two flows once and one for each job with a flow", strings.Count(page, "data-place="))
	}
	if !strings.Contains(page, `<span class="repository">app</span> / <a href=`) || strings.Contains(page, "<th>Repository</th>") {
		t.Error("the repository should be before the name of the job, without a column of its own")
	}
	f.Route = nil
	if _, page := get(t, h, "/jobs"); strings.Contains(page, ">Flow</th>") || strings.Contains(page, `class="flow-of"`) || strings.Contains(page, `id="ways"`) {
		t.Error("there is a column about flows without the setting")
	}
}

// A full page with flows, to look at it.
func TestFlowPage(t *testing.T) {
	dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS")
	if dir == "" {
		t.Skip("needs RUNNER_FLEET_TEST_CHARTS")
	}
	f, log := full()
	f = routed(elsewhere(f))
	label := map[string]string{"GitHub": "ubuntu-24.04", "Ubicloud": "ubicloud-standard-2"}
	for i := range f.Elsewhere.Ended {
		j := &f.Elsewhere.Ended[i]
		j.URL, j.Machine = fmt.Sprintf("https://github.com/%s/actions/runs/%d", j.Repository, 5000+i), label[j.Place]
	}
	for i := range f.Ended {
		f.Ended[i].Trigger = status.Trigger{Event: "pull_request", Branch: "fix", PR: 1234}
	}
	seen := map[string]bool{}
	add := func(url, place, label string) {
		if n := len(seen); url != "" && !seen[url] && n%7 != 3 {
			f.Route.Answers = append(f.Route.Answers, status.Answer{URL: url, At: now.Add(-25 * time.Hour), Jobs: []status.Sent{{Name: "x", Kind: []string{"test", "release", "build"}[n%3], Place: place, Fleet: label == "", Label: label, Jobs: 9}}})
		}
		seen[url] = true
	}
	for _, j := range f.Current {
		add(j.URL, j.Profile, "")
	}
	for _, j := range f.Ended {
		add(j.URL, j.Profile, "")
	}
	for _, j := range f.Elsewhere.Ended {
		add(j.URL, j.Place, j.Machine)
	}
	h := web.New(func() status.Fleet { return f }, log, "test")
	for name, path := range map[string]string{"flow-now": "/", "flow-jobs": "/jobs"} {
		_, page := get(t, h, path)
		if err := os.WriteFile(dir+"/"+name+".html", []byte(page), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, css := get(t, h, "/style.css")
	_ = os.WriteFile(dir+"/style.css", []byte(css), 0o600)
}
