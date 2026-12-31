package web_test

import (
	"os"
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func TestRouteMetrics(t *testing.T) {
	if _, text := get(t, server(func() status.Fleet { return status.Fleet{} }), "/metrics"); strings.Contains(text, "runner_fleet_route") {
		t.Error("there are metrics about places without the setting")
	}
	_, text := get(t, server(func() status.Fleet {
		return status.Fleet{Route: &status.Route{Label: "fleet-route", Failed: 2, Places: []status.RoutePlace{
			{Name: "GitHub", Sent: 5, Limited: true, Minutes: 120, MaxMinutes: 1600, Unknown: "nobody knows"}, {Name: "fleet", Fleet: true, Sent: 3},
		}}}
	}), "/metrics")
	for _, want := range []string{
		`runner_fleet_route_jobs_sent_total{place="GitHub",fleet="false"} 5`, `runner_fleet_route_jobs_sent_total{place="fleet",fleet="true"} 3`, "runner_fleet_route_failed_answers_total 2",
		`runner_fleet_route_minutes{place="GitHub",fleet="false"} 120`, `runner_fleet_route_minutes_limit{place="GitHub",fleet="false"} 1600`,
		`runner_fleet_route_limit_unknown{place="GitHub",fleet="false"} 1`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("the metrics lack %s", want)
		}
	}
	for _, not := range []string{`runner_fleet_route_jobs{`, `runner_fleet_route_limit_unknown{place="fleet"`} {
		if strings.Contains(text, not) {
			t.Errorf("the metrics have %s", not)
		}
	}
}

// routed has three kinds of jobs at a time when GitHub has no minutes left.
func routed(f status.Fleet) status.Fleet {
	github, other, fleet := status.RouteWay{Name: "GitHub", Label: "ubuntu-24.04", Step: 1}, status.RouteWay{Name: "Ubicloud", Label: "ubicloud-standard-2", Step: 2}, status.RouteWay{Name: "fleet", Fleet: true, Label: "fleet", Step: 3}
	f.Route = &status.Route{Label: "fleet-route", Repositories: []string{"example/app", "example/shop"}, Kinds: []status.RouteKind{
		{Name: "build", Ways: []status.RouteWay{github, other, fleet}, Now: 1, GoesTo: "Ubicloud"}, {Name: "release", Ways: []status.RouteWay{github, fleet}, Now: 1, GoesTo: "fleet"},
		{Name: "test", Ways: []status.RouteWay{github, other, fleet}, Now: 1, GoesTo: "Ubicloud"},
	}, Places: []status.RoutePlace{
		{Name: "GitHub", Sent: 41, Limited: true, Jobs: 2, MaxJobs: 10, Minutes: 1594, MaxMinutes: 1600, Full: status.FullMinutes},
		{Name: "Ubicloud", Sent: 1, Limited: true, Minutes: 412, MaxMinutes: 1000}, {Name: "fleet", Fleet: true, Sent: 3},
	}}
	return f
}

func TestRoutePage(t *testing.T) {
	f, log := full()
	h := web.New(func() status.Fleet {
		if f.Route != nil { // here each place is as full for every label
			for _, k := range f.Route.Kinds {
				for i := range k.Ways {
					for _, p := range f.Route.Places {
						if p.Name == k.Ways[i].Name {
							k.Ways[i].Full = p.Full
						}
					}
				}
			}
		}
		return f
	}, log, "test")
	if _, page := get(t, h, "/"); strings.Contains(page, "Where new jobs go") {
		t.Error("there is a block about places without the setting")
	}
	f = routed(f)
	block := func(name string) string {
		_, page := get(t, h, "/")
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/route-"+name+".html", []byte(page), 0o600)
		}
		_, page, _ = strings.Cut(page, `id="section-route"`)
		page, _, _ = strings.Cut(page, "</section>")
		return page
	}
	check := func(name string, want ...string) {
		t.Helper()
		page := block(name)
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: the block lacks %q:\n%s", name, w, page)
			}
		}
	}
	count := func(page string, want map[string]int) {
		t.Helper()
		for text, n := range want {
			if got := strings.Count(page, text); got != n {
				t.Errorf("%d times %q, want %d:\n%s", got, text, n, page)
			}
		}
	}
	const now, meter = `<li class="now"><p>● Jobs go here now</p>`, "<meter "
	check("minutes", ">build, test</h3>", ">release</h3>", "those of example/app, example/shop", "<small>full until 1 Jan</small>", `title="1,594 of 1,600 min used, 2 of 10 jobs. 41 jobs sent here`,
		`<meter max="1000" value="412" aria-hidden="true"></meter><small>412 of 1,000 min</small>`, "1 job sent here", "<li><p>When it is full</p>", "<small>31 jobs, no limit</small>")
	count(block("minutes"), map[string]int{`<div class="flow"`: 2, now: 2, `<li class="closed"><p>▲ Full</p>`: 2, `<li class="full"`: 2, meter: 1})

	f.Route.Kinds[2].Repositories = []string{"example/app"}
	check("for some", `title="These jobs have the same places in the same order. test is only for example/app">build, test</h3>`)

	f.Route.Places[0].Full, f.Route.Places[0].Jobs = status.FullJobs, 10
	f.Route.Places[1].Full, f.Route.Places[1].Unknown = status.FullUnknown, "the jobs of example/app were not read lately"
	f.Route.Kinds[0].Now, f.Route.Kinds[2].Now, f.VMHours = 2, 2, 40
	check("full", "<small>10 of 10 jobs</small>", "<small>use not known</small>", "Not known, because the jobs of example/app were not read lately.", "<p>▲ Skipped</p>", "▲ no new VMs</span>, 31 jobs")

	// Places that share the jobs, and before that a start.
	f.Route.Kinds = f.Route.Kinds[2:]
	k := &f.Route.Kinds[0]
	k.Ways[1].Step, k.Ways[2].Step, k.Now, f.VMHours = 1, 2, 2, 1
	f.Route.Starting = true
	f.Route.Places[0].Full, f.Route.Places[0].Unknown = status.FullUnknown, "the jobs of example/app were not read lately"
	check("starting", "<li><p>Just started</p>")
	count(block("starting"), map[string]int{`<i class="works"></i> counting</small>`: 2, now: 1, "▲": 0})
	f.Route.Starting, k.Now = false, 1
	f.Route.Places[0].Full, f.Route.Places[0].Unknown, f.Route.Places[0].Jobs, f.Route.Places[0].Minutes = "", "", 3, 700
	f.Route.Places[1].Full, f.Route.Places[1].Unknown = "", ""
	check("shared", "<li><p>When those are full</p>", "<small>700 of 1,600 min</small>")
	count(block("shared"), map[string]int{now: 1, meter: 2, `class="full"`: 0})
	f.Route.Places[0].Jobs = 9
	check("jobs", "<small>9 of 10 jobs</small>") // the limit that is used more
	f.Route.Places[0].Full, f.Route.Places[0].Minutes, f.Route.Places[0].MaxMinutes, f.Route.Places[0].Jobs = status.FullMinutes, 2578, 1, 3
	f.Route.Places[1].Weighted, k.Ways[1].CountsAs = true, 2
	check("above", "2,578 min used, the limit is 1, 3 of 10 jobs.", "one of such a job counts as 2.")
	count(block("above"), map[string]int{now: 1, meter: 1, `<li class="full"`: 1})
	f.Route.Places[1].Full, k.Now = status.FullMinutes, 2
	count(block("none"), map[string]int{now: 1, meter: 0, "<small>full until 1 Jan</small>": 2})
}

func TestRoutePaid(t *testing.T) {
	f, log := full()
	f = routed(f)
	h := web.New(func() status.Fleet { return f }, log, "test")
	k := &f.Route.Kinds[1]
	k.Name = "sensitive"
	k.Ways = []status.RouteWay{{Name: "GitHub", Label: "ubuntu-24.04", Step: 1, Full: status.FullMinutes}, {Name: "Ubicloud", Label: "ubicloud-standard-2", Step: 2, Paid: true}}
	k.Now, k.GoesTo = 1, "Ubicloud"
	place := &f.Route.Places[1]
	check := func(name string, want ...string) {
		t.Helper()
		_, page := get(t, h, "/")
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/paid-"+name+".html", []byte(page), 0o600)
		}
		_, page, _ = strings.Cut(page, `class="routes"`)
		page, _, _ = strings.Cut(page, `id="section-jobs"`)
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: the blocks lack %q:\n%s", name, w, page)
			}
		}
	}
	const now = `<li class="now"><p>● Jobs go here now</p>`
	check("before", now, "<small>412 of 1,000 min, then paid</small>", "such jobs still go here and may cost money")
	place.Minutes, place.Full, k.Ways[1].Past = 1204, status.FullMinutes, status.FullMinutes
	check("after", now, "<small>1,204 min, may be paid</small>", "used up, may be paid for sensitive</small>")
	k.Now, k.GoesTo, k.Ways[0].Full, k.Ways[0].Past, f.Route.Places[0].Jobs, f.Route.Places[0].Minutes = 0, "GitHub", "", status.FullJobs, 10, 700
	check("waits", now, "<small>10 of 10 jobs, more may wait</small>")
	place.Unknown, k.Ways[1].Past = "nobody knows", status.FullUnknown
	check("unknown", "<small>use not known, may be paid</small>")
}
