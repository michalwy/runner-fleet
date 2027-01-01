package web_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func TestFilterJobs(t *testing.T) {
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	f := status.Fleet{
		Name: "example", Now: now, Active: true, Profiles: []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}},
		Queues: []status.Queue{{Repository: "example/app", Profile: "fleet"}, {Repository: "example/quiet", Profile: "fleet"}},
		Current: []status.Current{
			{Name: "lint", Repository: "example/app", Queued: ago(1), Trigger: status.Trigger{Event: "push", Branch: "main"}}, {Name: "deploy", Repository: "example/app", Queued: ago(2), Starting: true},
			{Name: "End-to-end tests", Repository: "example/app", Queued: ago(4), Started: ago(3), Cloud: "aws", URL: "https://github.com/example/app/actions/runs/1", Trigger: status.Trigger{Event: "pull_request", Branch: "fix", PR: 12}},
		},
		Ended: []status.Job{
			{Name: "unit tests", Repository: "example/app", Result: "succeeded", Ended: ago(5), Cloud: "google"}, {Name: "build", Repository: "example/app", Result: "failed", Lost: true, Ended: ago(6), Cloud: "aws"},
			{Name: "Tests <b>", Repository: "example/app", Result: "failed", Ended: ago(7), Cloud: "google", Trigger: status.Trigger{Event: "schedule", Branch: "main"}},
		},
		Elsewhere: &status.Elsewhere{
			Places:  []string{"Ubicloud", "GitHub"},
			Current: []status.Current{{Name: "docs tests", Repository: "example/docs", Queued: ago(2), Started: ago(1), Place: "GitHub"}},
			Ended:   []status.Job{{Name: "storybook", Repository: "example/app", Result: "canceled", Ended: ago(8), Place: "Ubicloud", Trigger: status.Trigger{Event: "pull_request", Branch: "old"}}},
		},
	}
	h := web.New(func() status.Fleet { return f }, nil, "test")
	names := func(page string) (all []string) {
		for _, m := range regexp.MustCompile(`<td class="name" title="example/[a-z]+ / ([^"]*)"`).FindAllStringSubmatch(page, -1) {
			all = append(all, m[1])
		}
		return all
	}
	all := []string{"lint", "deploy", "docs tests", "End-to-end tests", "unit tests", "build", "Tests &lt;b&gt;", "storybook"}
	for query, want := range map[string][]string{
		"":                                all,
		"?state=&where=&name=++":          all,
		"?state=waiting":                  {"lint", "deploy"},
		"?state=running":                  {"docs tests", "End-to-end tests"},
		"?state=failed":                   {"build", "Tests &lt;b&gt;"},
		"?state=lost":                     {"build"},
		"?state=canceled":                 {"storybook"},
		"?where=aws":                      {"End-to-end tests", "build"},
		"?where=GitHub":                   {"docs tests"},
		"?for=main":                       {"lint"},
		"?for=PR":                         {"End-to-end tests", "storybook"},
		"?for=PR+12":                      {"End-to-end tests"},
		"?for=schedule":                   {"Tests &lt;b&gt;"},
		"?repository=example%2Fdocs":      {"docs tests"},
		"?repository=example%2Fquiet":     nil,
		"?name=+TESTS":                    {"docs tests", "End-to-end tests", "unit tests", "Tests &lt;b&gt;"},
		"?name=%3Cb%3E":                   {"Tests &lt;b&gt;"},
		"?name=tests&where=google":        {"unit tests", "Tests &lt;b&gt;"},
		"?name=tests&jobs=fleet":          {"End-to-end tests", "unit tests", "Tests &lt;b&gt;"},
		"?state=no&where=no&repository=x": nil,
	} {
		code, page := get(t, h, "/jobs"+query)
		if got := names(page); code != 200 || !slices.Equal(got, want) {
			t.Errorf("%q: %d, %q, want %q", query, code, got, want)
		}
		if len(want) == len(all) == strings.Contains(page, "jobs fit.") || len(want) == len(all) == strings.Contains(page, ">Clear</a>") {
			t.Errorf("%q: only a choice is to be named and cleared", query)
		}
	}

	_, page := get(t, h, "/jobs?last=6h&sort=failed&state=failed&where=GitHub&name=%22x%22")
	for _, want := range []string{
		"<b>0 of 8 jobs fit.</b>", `<a href="jobs?last=6h&amp;name=%22x%22&amp;sort=failed&amp;state=failed&amp;where=GitHub" aria-current="true">All</a>`,
		`<a href="jobs?jobs=fleet&amp;last=6h&amp;name=%22x%22&amp;sort=failed&amp;state=failed">Fleet</a>`, // the fleet is not at GitHub
		`<a href="jobs?last=6h&amp;sort=failed">Clear</a>`, `<input type="hidden" name="last" value="6h"><input type="hidden" name="sort" value="failed">`,
		`name="name" value="&#34;x&#34;"`, `<option value="failed" selected>failed</option><option value="canceled">cancelled</option><option value="lost">VM lost</option>`,
		`<option value="">All</option><option value="aws">AWS</option><option value="google">Google Cloud</option><option value="GitHub" selected>GitHub</option><option value="Ubicloud">Ubicloud</option>`,
		`<option value="example/app">app</option><option value="example/docs">docs</option><option value="example/quiet">quiet</option>`,
		`<a href="./?last=6h&amp;sort=failed">Back to example</a>`, `id="lost"`, `data-seen=`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if _, page := get(t, h, "/jobs?for=PR+12"); !strings.Contains(page, `<option value="PR">Pull requests</option><option value="main">main</option><option value="schedule">schedule</option><option value="PR 12" selected>PR 12</option>`) ||
		!strings.Contains(page, `<td class="for"><a href="https://github.com/example/app/pull/12" title="Pull request 12 from fix" target="_blank" rel="noopener">PR 12</a></td>`) {
		t.Error("the pull request is not to be seen")
	}
	if _, page := get(t, h, "/jobs?where=azure&jobs=fleet"); !strings.Contains(page, `<option value="azure" selected>azure</option>`) || !strings.Contains(page, `<a href="jobs?where=azure">All</a>`) {
		t.Error("what is chosen is not in its list any more")
	}
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		big, _ := full()
		big = elsewhere(big)
		_, page := get(t, newServer(func() status.Fleet { return big }), "/jobs?state=failed&name=test")
		_ = os.WriteFile(dir+"/jobs-filtered.html", []byte(page), 0o600)
	}
}

// TestJobsOfRepos chooses between the private and the public repositories.
func TestJobsOfRepos(t *testing.T) {
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	f := status.Fleet{
		Name: "example", Now: now, Active: true, Profiles: []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}},
		Queues:  []status.Queue{{Repository: "example/app", Profile: "fleet", Waiting: 2}, {Repository: "example/opened", Profile: "fleet", Paused: true}},
		Current: []status.Current{{Name: "lint", Repository: "example/app", Queued: ago(1)}},
		Ended:   []status.Job{{Name: "build", Repository: "example/app", Result: "succeeded", Ended: ago(5)}, {Name: "early", Repository: "example/opened", Result: "succeeded", Ended: ago(6)}},
		Elsewhere: &status.Elsewhere{
			Places: []string{"GitHub"}, Public: map[string]bool{"example/docs": true, "example/site": false},
			Current: []status.Current{{Name: "docs tests", Repository: "example/docs", Queued: ago(2), Started: ago(1), Place: "GitHub"}},
			Ended:   []status.Job{{Name: "deploy", Repository: "example/site", Result: "succeeded", Ended: ago(7), Place: "GitHub"}, {Name: "new", Repository: "example/new", Result: "succeeded", Ended: ago(8), Place: "GitHub"}},
			Jobless: []status.Run{{Workflow: "pages", Repository: "example/docs", URL: "https://github.com/example/docs/actions/runs/9", Since: ago(3)}},
		},
	}
	h := newServer(func() status.Fleet { return f })
	const unsure = "1 of repositories of which it is not known yet whether they are public"
	for query, want := range map[string][]string{
		"":                          {"pages", "lint", "docs tests", "build", "early", "deploy", "new"},
		"?repos=other":              {"pages", "lint", "docs tests", "build", "early", "deploy", "new"},
		"?repos=private":            {"lint", "build", "deploy"},
		"?repos=public":             {"pages", "docs tests", "early"},
		"?repos=private&jobs=fleet": {"lint", "build"},
		"?repos=public&jobs=fleet":  {"pages", "early"},
	} {
		for _, path := range []string{"/", "/jobs"} {
			_, page := get(t, h, path+query)
			var got []string
			for _, m := range regexp.MustCompile(`<td class="name" title="example/[a-z]+ / ([^"]*)"`).FindAllStringSubmatch(page, -1) {
				got = append(got, m[1])
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s%s: %q, want %q", path, query, got, want)
			}
			if only := strings.Contains(query, "repos=p") && !strings.Contains(query, "fleet"); strings.Contains(page, unsure) != only {
				t.Errorf("%s%s: the jobs that may be missing are wrong", path, query)
			}
			if strings.Contains(page, "1 that wait and whose names") == strings.Contains(query, "public") {
				t.Errorf("%s%s: the jobs without a name are wrong", path, query)
			}
		}
	}
	for path, want := range map[string][]string{
		"/?last=6h&repos=private": {`<a href="?jobs=fleet&amp;last=6h&amp;repos=private">Fleet</a>`, `<a href="?last=6h">All repos</a><a href="?last=6h&amp;repos=private" aria-current="true">Private</a><a href="?last=6h&amp;repos=public">Public</a>`, `<a href="jobs?last=6h&amp;repos=private">All jobs</a>`},
		"/jobs?repos=private&repository=example%2Fapp&state=failed": {
			`<a href="jobs?repository=example%2Fapp&amp;state=failed">All repos</a>`, `<a href="jobs?repos=public&amp;state=failed">Public</a>`, // the chosen repository is private
			`<input type="hidden" name="repos" value="private">`, `<a href="jobs?repos=private">Clear</a>`, `<option value="">All</option><option value="example/app" selected>app</option><option value="example/site">site</option></select>`},
		"/jobs?repos=private": {"and the 2 that ended in the last 24 hours, the newest first, also outside the fleet, of private repositories."},
	} {
		_, page := get(t, h, path)
		for _, one := range want {
			if !strings.Contains(page, one) {
				t.Errorf("%s lacks %s", path, one)
			}
		}
	}
	f.Ended, f.Queues, f.Elsewhere.Current, f.Elsewhere.Jobless = nil, f.Queues[:1], nil, nil
	for _, path := range []string{"/?repos=public", "/jobs?repos=public"} {
		if _, page := get(t, h, path); !strings.Contains(page, "No job of a public repository.") || strings.Contains(page, `<table class="jobs">`) {
			t.Errorf("%s does not say that there is no job", path)
		}
	}
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		big, _ := full()
		big = elsewhere(big)
		big.Elsewhere.Public = map[string]bool{"example/shop-frontend": true}
		for name, path := range map[string]string{"repos": "/?repos=private", "repos-jobs": "/jobs?repos=private"} {
			_, page := get(t, newServer(func() status.Fleet { return big }), path)
			_ = os.WriteFile(dir+"/"+name+".html", []byte(page), 0o600)
		}
	}
	f.Elsewhere = nil
	if _, page := get(t, h, "/"); strings.Contains(page, "All repos") {
		t.Error("there is a choice although only the fleet is known, which has private repositories only")
	}
}

// TestJobsOfProfiles has the widest list of jobs: with the profile of each, and with some that GitHub has only counted.
func TestJobsOfProfiles(t *testing.T) {
	f, _ := full()
	f = elsewhere(f)
	for _, name := range []string{"fleet-large", "fleet-release"} {
		f.Profiles = append(f.Profiles, status.Profile{Name: name, Variants: make([]status.Variant, 1)})
	}
	for i := range f.Ended {
		f.Ended[i].Profile, f.Ended[i].Trigger = f.Profiles[i%3].Name, status.Trigger{Event: "pull_request", Branch: "fix", PR: 1234}
		if i%4 == 0 {
			f.Ended[i].Repository, f.Ended[i].Ran, f.Ended[i].Waited = "example/shop-frontend-cloud", 83*time.Minute, 12*time.Minute+34*time.Second
		}
	}
	for i, profile := range map[int]string{1: "fleet-large", 2: "fleet-release", 4: "fleet-large", 7: "fleet-large"} {
		f.VMs[i].Profile = profile
	}
	for i := range f.Current {
		f.Current[i].Profile = "fleet"
		if !f.Current[i].Started.IsZero() {
			f.Current[i].Cost = 0.0123 * float64(i%5+1)
		}
	}
	f.Current = append([]status.Current{{Repository: "example/app", Profile: "fleet-large", Queued: now.Add(-3 * time.Second)}, {Repository: "example/app", Profile: "fleet-large"}}, f.Current...)
	h := newServer(func() status.Fleet { return f })
	_, page := get(t, h, "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/jobs-profiles.html", []byte(page), 0o600)
	}
	for _, want := range []string{
		`<th>Profile</th>`, `<small>Ubicloud</small></td>`, `<td title="Not known yet">–</td>`, `title="The VM was taken away. The job is repeated"`,
		`name follows</span></td>
    <td class="for"><span title=""></span></td>
    <td class="profile" title="fleet-large"><span></span>fleet-large</td>
    <td class="n">3s</td><td class="n">–</td>`,
	} {
		if !strings.Contains(untimed(page), want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	headings := func() string {
		_, page := get(t, h, "/")
		var all []string
		for _, m := range regexp.MustCompile(`<h3 class="of">(.*?)</h3>`).FindAllStringSubmatch(page, -1) {
			all = append(all, regexp.MustCompile(`<[^>]*>`).ReplaceAllString(m[1], ""))
		}
		return strings.Join(all, "; ")
	}
	// The VM of "fleet" that finishes is full, and the broken and the deleted one take no job. The one that starts has no free slot yet.
	if got, want := headings(), "fleet 4 VMs, 11 jobs, 0 free slots; fleet-large 3 VMs, 7 jobs, 1 free slot; fleet-release 1 VM, 4 jobs, 0 free slots"; got != want {
		t.Errorf("the VMs are listed as %q, want %q", got, want)
	}
	f.Profiles = f.Profiles[1:] // somebody has taken one out of the configuration
	if got := headings(); !strings.HasPrefix(got, "fleet-large ") || !strings.Contains(got, "; fleet 4 VMs") {
		t.Errorf("a profile that is gone is not the last one: %q", got)
	}
	f.Profiles = append([]status.Profile{{Name: "fleet"}}, f.Profiles...)
	_, page = get(t, h, "/jobs?profile=fleet-large")
	if !strings.Contains(page, `<option value="fleet-large" selected>fleet-large</option>`) || strings.Contains(page, `<td class="profile" title="fleet">`) || strings.Contains(page, "<small>Ubicloud</small>") || strings.Count(page, "</i> waiting</span>") != 2 {
		t.Error("the list has other profiles than the chosen one")
	}
}
