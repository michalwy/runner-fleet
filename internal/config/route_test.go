package config

import (
	"os"
	"strings"
	"testing"
)

func TestRoute(t *testing.T) {
	b, err := os.ReadFile("testdata/earlier/all-fields.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	part := func(from, to string) string { // what is between two lines
		_, rest, _ := strings.Cut(text, "\n"+from)
		if to != "" {
			rest, _, _ = strings.Cut(rest, "\n"+to)
		}
		return "\n" + from + rest
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"nobody asks":             {", route: true", "", "no repository has route: true"},
		"no route":                {part("route:", ""), "", "repositories[0].route: it needs route"},
		"a profile as label":      {"label: fleet-route", "label: fleet-release", "whose jobs need a VM"},
		"an unknown place":        {"place: Example, max", "place: Elsewhere, max", `elsewhere.places has no "Elsewhere"`},
		"an unknown profile":      {"profile: fleet, max", "profile: slow, max", `there is no profile "slow"`},
		"two places at once":      {"profile: fleet, max", "place: GitHub, profile: fleet, max", "exactly one of place and profile"},
		"twice":                   {"place: Example, max_minutes_per_month: 500", "place: GitHub, max_jobs: 5", "it is there twice"},
		"nothing":                 {"max_minutes_per_month: 500", "max_jobs: 0", "above 0"},
		"minutes of the fleet":    {"max_jobs: 20", "max_minutes_per_month: 20", "only for a place"},
		"a limit for the last":    {"      - { profile: fleet }\n      - { profile: fleet-release }", "      - { profile: fleet }", "the last place must have no limit"},
		"no label":                {"place: Example, runs_on: example-large", "place: Example", "need the label of a runner there"},
		"a label too many":        {"      - { profile: fleet }", "      - { profile: fleet, runs_on: x }", "a profile is its own label"},
		"a label of another":      {"runs_on: ubuntu-24.04", "runs_on: example-large", "its limit would not count it"},
		"a profile not for it":    {"profiles: [fleet, fleet-release, fleet-fresh], priority", "profiles: [fleet, fleet-fresh], priority", `"fleet-release", which is not in its profiles`},
		"shared without a limit":  {"    - { place: Example, max_minutes_per_month: 500 }\n", "", "kinds.shared[1]: places that share the jobs need a limit each"},
		"a position of nothing":   {"      - [{ place: GitHub, runs_on: ubuntu-22.04 }, { place: Example, runs_on: example-small }]", "      - []", "has no place"},
		"a kind for nobody":       {"repositories: [example/app]\n", "repositories: []\n", "repositories is empty"},
		"a kind for a gap":        {"repositories: [example/app]\n", "repositories:\n", "repositories is empty"},
		"a kind for a stranger":   {"repositories: [example/app]\n", "repositories: [example/other]\n", `route.kinds.large.repositories: "example/other" is not one of`},
		"for one that never asks": {"repositories: [example/app]\n", "repositories: [example/app, example/api]\n", `"example/api" is not one of`},
		"a kind without places":   {"places:\n        - { profile: fleet-fresh }", "places: []", "route.kinds.large: need at least one place"},
		"a misspelled list":       {"repositories: [example/app]\n", "repository: [example/app]\n", "repository"},
		"not in its profiles":     {"fleet-release, fleet-fresh], priority", "fleet-release], priority", `"fleet-fresh", which is not in its profiles`},
		"a misspelled field":      {"runs_on: example-small", "run_on: example-small", "run_on"},
		"counted backwards":       {"counts_as: { example-large: 2 }", "counts_as: { example-large: -2 }", "elsewhere.places[0].counts_as.example-large"},
		"not a number":            {"counts_as: { example-large: 2 }", "counts_as: { example-large: .nan }", "elsewhere.places[0].counts_as.example-large"},
		"no free minutes":         {"free_minutes_per_month: 1250", "free_minutes_per_month: -1", "elsewhere.places[0].free_minutes_per_month: need a number"},
		"free without a number":   {"free_minutes_per_month: 1250", "free_minutes_per_month: some", "some"},
		"not a label":             {"counts_as: { example-large: 2 }", `counts_as: { "[": 2 }`, "elsewhere.places[0].counts_as: need labels"},
		"minutes and no history":  {part("history:", "elsewhere:"), "", "it needs history"},
		"nobody looks elsewhere":  {part("elsewhere:", "route:"), "", "it needs elsewhere"},
		"paid, but not last":      {"{ place: GitHub, runs_on: ubuntu-26.04 }", "{ place: GitHub, runs_on: ubuntu-26.04, paid: true }", "kinds.paid[0].paid: only in the last position"},
		"last and not paid":       {", paid: true", "", "kinds.paid: the last place must have no limit, or paid: true"},
		"a paid fleet":            {"{ place: Example, runs_on: example-tiny, paid: true }", "{ profile: fleet, paid: true }", "the fleet has no free minutes"},
		"paid without minutes":    {"max_minutes_per_month: 500", "max_jobs: 5", "it needs max_minutes_per_month for Example"},
	} {
		if strings.Count(text, c.old) != 1 {
			t.Fatalf("%s: %q is there %d times", name, c.old, strings.Count(text, c.old))
		}
		if _, err := Parse([]byte(strings.Replace(text, c.old, c.new, 1))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if w := c.Route.Kinds["test"].Places; len(w) != 3 || w[0].Label() != "ubuntu-24.04" || w[1].Label() != "fleet" || c.Route.Limits[0].MaxMinutes != 2000 || c.Route.Limits[2].MaxJobs != 20 {
		t.Errorf("%+v", c.Route)
	}
	if w := c.Route.Kinds["test"].Places; w[0].Step != 0 || w[1].Step != 1 || w[2].Step != 2 {
		t.Errorf("places in order: %+v", w)
	}
	if w := c.Route.Kinds["paid"].Places; len(w) != 2 || w[0].Paid || !w[1].Paid {
		t.Errorf("a place that may be paid: %+v", w)
	}
	if w := c.Route.Kinds["shared"].Places; len(w) != 3 || w[0].Step != 0 || w[1].Step != 0 || w[2].Step != 1 || w[1].Label() != "example-small" {
		t.Errorf("places that share the jobs: %+v", w)
	}
}

// A kind for some repositories opens its profile to nobody else.
func TestRouteKindForSome(t *testing.T) {
	b, err := os.ReadFile("testdata/earlier/all-fields.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const api = "{ name: example/api, profiles: [fleet"
	asks := func(profiles string) string {
		return strings.Replace(string(b), api+"] }", api+profiles+"], route: true }", 1)
	}
	c, err := Parse([]byte(asks(", fleet-release")))
	if err != nil {
		t.Fatal(err)
	}
	if k := c.Route.Kinds["large"]; !k.For("example/app") || k.For("example/api") || len(k.Places) != 1 || !c.Route.Kinds["test"].For("example/api") {
		t.Errorf("%+v", c.Route.Kinds)
	}
	all := strings.Replace(asks(", fleet-release"), "      repositories: [example/app]\n", "", 1)
	if _, err := Parse([]byte(all)); err == nil || !strings.Contains(err.Error(), `repositories[1].route: jobs may be sent to "fleet-fresh"`) {
		t.Errorf("the same kind for all: %v", err)
	}
	_, rest, _ := strings.Cut(asks(""), "\n    large:")
	before, _, _ := strings.Cut(asks(""), "\n  kinds:")
	if _, err := Parse([]byte(before + "\n  kinds:\n    large:" + rest)); err == nil || !strings.Contains(err.Error(), "repositories[1].route: there is no kind of job that it may use") {
		t.Errorf("a repository without a kind: %v", err)
	}
}
