package web_test

import (
	"os"
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

const (
	atGitHub = `<a class="run" href="https://github.com/example/app/actions/runs/`
	jobPage  = `<a href="statistics?job=example%2Fapp%7CCI%7C`
)

// row is the line of a table, or the job of a VM, with a text in it.
func row(t *testing.T, page, text string) string {
	t.Helper()
	i := strings.Index(page, text)
	if i < 0 {
		t.Fatalf("the page lacks %q", text)
	}
	from := max(strings.LastIndex(page[:i+3], "<tr"), strings.LastIndex(page[:i+3], "<li"))
	line, _, _ := strings.Cut(page[from:], "\n    <td class=\"for\"")
	line, _, _ = strings.Cut(line, "</li>")
	return line
}

// links is a fleet with each kind of job that a list can have.
func links() status.Fleet {
	run := func(id string) string { return "https://github.com/example/app/actions/runs/" + id }
	job := func(name, workflow, id string) status.Current {
		return status.Current{Name: name, Workflow: workflow, Repository: "example/app", URL: run(id), Queued: now.Add(-60e9)}
	}
	running := job("test (1/4)", "CI", "1/job/1")
	running.Started, running.Runner, running.Cloud = now.Add(-30e9), "vm-1", "google"
	outer := job("storybook", "CI", "7/job/1")
	outer.Place = "Ubicloud"
	nameless := job("", "", "")
	nameless.URL = ""
	return status.Fleet{
		Now: now, Active: true,
		Current: []status.Current{
			running, job("same run", "", "1/job/1"), job("known", "", "2/job/1"), job("two", "", "3/job/1"), job("new", "", "4/job/1"), nameless,
		},
		Ended: []status.Job{
			{Name: "known", Workflow: "CI", Repository: "example/app", URL: run("5/job/1"), Result: "succeeded", Ended: now.Add(-3600e9), Ran: 60e9},
			{Name: "two", Workflow: "CI", Repository: "example/app", URL: run("5/job/2"), Result: "succeeded", Ended: now.Add(-3600e9), Ran: 60e9},
			{Name: "two", Workflow: "Nightly", Repository: "example/app", URL: run("6/job/1"), Result: "failed", Ended: now.Add(-3600e9), Ran: 60e9},
		},
		Elsewhere: &status.Elsewhere{Current: []status.Current{outer}},
		VMs: []status.VM{{Name: "vm", Slots: 1, State: status.Ready, Created: now.Add(-600e9), Machine: status.Machine{Cloud: "google", Type: "n4d-standard-8"}, Runners: []status.Runner{
			{Name: "vm-1", Busy: true, Job: "test (1/4)", Workflow: "CI", Repository: "example/app", URL: run("1/job/1"), Started: now.Add(-30e9)},
		}}},
	}
}

// The name of a job leads to its page in the statistics, and the icon to the run at GitHub.
func TestJobLinks(t *testing.T) {
	f := links()
	h := web.New(func() status.Fleet { return f }, status.NewLog(nil), "test")
	h.Past = &past{}
	for _, path := range []string{"/", "/jobs"} {
		_, page := get(t, h, path)
		for name, want := range map[string]string{"test (1/4)": "test", "same run": "same&#43;run", "known": "known", "storybook": "storybook"} { // the parts of a matrix are one job
			if line := row(t, page, `title="`+name+`"`); !strings.Contains(line, atGitHub) || !strings.Contains(line, jobPage+want+`">`+name+"</a>") {
				t.Errorf("%s: the links of %q: %s", path, name, line)
			}
		}
		for _, name := range []string{"two", "new"} { // nobody knows which one it is
			if line := row(t, page, `title="`+name+`"`); !strings.Contains(line, atGitHub) || strings.Contains(line, "statistics?") {
				t.Errorf("%s: the links of %q: %s", path, name, line)
			}
		}
		if line := row(t, page, "name follows"); strings.Contains(line, "<a ") {
			t.Errorf("%s: a job without a name: %s", path, line)
		}
	}
	_, page := get(t, h, "/")
	if !strings.Contains(page, `id="zoom" title="Larger" aria-label="Larger" hidden>`) || strings.Count(page, " data-large") != 3 {
		t.Error("nothing makes the state, the jobs and the VMs larger, or it is there without the script")
	}
	if line := row(t, page, `<li><span title="test (1/4)">`); !strings.Contains(line, atGitHub) || !strings.Contains(line, jobPage+`test">`) {
		t.Errorf("the job of a VM: %s", line)
	}

	h.Past = nil
	for _, path := range []string{"/", "/jobs"} {
		_, page := get(t, h, path)
		if line := row(t, page, `title="known"`); strings.Contains(page, "statistics?") || strings.Contains(page, `class="run"`) || !strings.Contains(line, `2/job/1" target="_blank" rel="noopener">known</a>`) {
			t.Errorf("%s: without a database there is no page of a job: %s", path, line)
		}
	}
}

// The page of a job has its runs that have not ended too, unless it is about something else.
func TestRunsOfAJob(t *testing.T) {
	f := links()
	h := web.New(func() status.Fleet { return f }, status.NewLog(nil), "test")
	p := &past{}
	h.Past = p
	const job = "/statistics?job=example%2Fapp%7CCI%7C"
	last := func(path string) string {
		_, page := get(t, h, path)
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/one-job.html", []byte(page), 0o600)
		}
		_, page, _ = strings.Cut(page, `id="last"`)
		return page
	}
	if page := last(job + "test"); strings.Count(page, "</i> running") != 1 || !strings.Contains(page, "n4d-standard-8") || !strings.Contains(page, "</a> test (1/4)</td>") || !strings.Contains(page, " data-exact ") {
		t.Errorf("the run that goes on is not there, or not once: %s", page)
	}
	for _, path := range []string{job + "lint", job + "test&result=failed", job + "test&last=last-week", "/statistics?job=example%2Fapp%7CNightly%7Ctest"} {
		if strings.Contains(last(path), "</i> running") {
			t.Errorf("%s: a run that does not belong there", path)
		}
	}
	if page := last(job + "storybook"); !strings.Contains(page, "</i> waiting") {
		t.Error("a job outside the fleet that waits is not there")
	}
	p.empty = true
	if _, page := get(t, h, job+"known"); !strings.Contains(page, "</i> waiting") {
		t.Error("a job that has never ended has no runs")
	}
	if _, page := get(t, h, "/statistics?job=example%2Fapp%7CCI%7Cgone"); strings.Contains(page, `class="jobs"`) {
		t.Error("an empty list")
	}
}

// The line of a job has the colour of its state. A cancelled one has a sign like the others, and so has one that ended in a way without a word of
// its own.
func TestLinesOfJobs(t *testing.T) {
	f := links()
	f.Ended[0].Result, f.Ended[1].Result = "canceled", "skipped"
	p := &past{}
	h := web.New(func() status.Fleet { return f }, status.NewLog(nil), "test")
	h.Past = p
	for _, path := range []string{"/", "/jobs"} {
		_, page := get(t, h, path)
		if strings.Count(page, `<tr class="dim">`) != 1 || !strings.Contains(page, `<i class="stopped"></i> cancelled`) || !strings.Contains(page, `<i class="stopped other"></i> skipped`) {
			t.Errorf("%s: the cancelled job looks like the others", path)
		}
		for class, want := range map[string]int{"line-runs": 1, "line-failed": 1, "line-waits": strings.Count(page, "</i> waiting</span>")} {
			if n := strings.Count(page, `<tr class="`+class+`">`); n != want || n == 0 {
				t.Errorf("%s: %d lines are %s, want %d", path, n, class, want)
			}
		}
	}
}
