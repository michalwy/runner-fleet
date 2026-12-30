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
	check("minutes", ">build, test</h3>", ">release</h3>", "those of example/app, example/shop", "▲ no minutes until 1 Jan</span>", "1,594 of 1,600 min used, 2 of 10 jobs<", "● jobs go here now</span>",
		"412 of 1,000 min used<", "1 job sent here", `<span>has room</span>`, "no limit")
	if page := block("minutes"); strings.Count(page, "<li") != 5 || strings.Count(page, "<div class=") != 5 || strings.Count(page, `class="now"`) != 2 || strings.Count(page, `class="closed"`) != 2 {
		t.Errorf("want two lines with one place each that gets the jobs:\n%s", page)
	}
	f.Route.Places[0].Full, f.Route.Places[0].Jobs = status.FullJobs, 10
	f.Route.Places[1].Full, f.Route.Places[1].Unknown = status.FullUnknown, "the jobs of example/app were not read lately"
	f.Route.Kinds[0].Now, f.Route.Kinds[2].Now, f.VMHours = 2, 2, 40
	check("full", "▲ full</span>", "10 of 10 jobs<", "▲ use not known</span>", "Not known, because the jobs of example/app were not read lately.", "no job until it is", "▲ no new VMs</span>")

	// Places that share the jobs.
	f.Route.Kinds = f.Route.Kinds[2:]
	k := &f.Route.Kinds[0]
	k.Ways[1].Step, k.Ways[2].Step, k.Now, f.VMHours = 1, 2, 1, 1
	f.Route.Places[0].Full, f.Route.Places[0].Jobs, f.Route.Places[0].Minutes = "", 3, 700
	f.Route.Places[1].Full, f.Route.Places[1].Unknown = "", ""
	check("shared", "<span>has room</span>")
	if page := block("shared"); strings.Count(page, "<li") != 2 || strings.Count(page, `<div class="now"`) != 2 {
		t.Errorf("want two places side by side that both get jobs:\n%s", page)
	}
	f.Route.Places[0].Full, f.Route.Places[0].Minutes, f.Route.Places[0].MaxMinutes = status.FullMinutes, 2578, 1
	check("above", "2,578 min used, the limit is 1, 3 of 10 jobs<")
	f.Route.Places[1].Weighted, k.Ways[1].CountsAs = true, 2
	check("above", "412 of 1,000 counted min used<", "A minute of such a job counts as 2 there.")
	if page := block("above"); strings.Count(page, `<div class="now"`) != 1 || strings.Count(page, `<div class="closed"`) != 1 {
		t.Errorf("want only the other place to get jobs:\n%s", page)
	}
}
