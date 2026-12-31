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
		"nobody asks":            {", route: true", "", "no repository has route: true"},
		"no route":               {part("route:", ""), "", "repositories[0].route: it needs route"},
		"a profile as label":     {"label: fleet-route", "label: fleet-release", "whose jobs need a VM"},
		"an unknown place":       {"place: Example, max", "place: Elsewhere, max", `elsewhere.places has no "Elsewhere"`},
		"an unknown profile":     {"profile: fleet, max", "profile: slow, max", `there is no profile "slow"`},
		"two places at once":     {"profile: fleet, max", "place: GitHub, profile: fleet, max", "exactly one of place and profile"},
		"twice":                  {"place: Example, max_minutes_per_month: 500", "place: GitHub, max_jobs: 5", "it is there twice"},
		"nothing":                {"max_minutes_per_month: 500", "max_jobs: 0", "above 0"},
		"minutes of the fleet":   {"max_jobs: 20", "max_minutes_per_month: 20", "only for a place"},
		"a limit for the last":   {"      - { profile: fleet }\n      - { profile: fleet-release }", "      - { profile: fleet }", "the last place must have no limit"},
		"paid, but not last":     {"{ place: GitHub, runs_on: ubuntu-26.04 }", "{ place: GitHub, runs_on: ubuntu-26.04, paid: true }", "kinds.paid[0].paid: only in the last position"},
		"last and not paid":      {", paid: true", "", "kinds.paid: the last place must have no limit, or paid: true"},
		"a paid fleet":           {"{ place: Example, runs_on: example-tiny, paid: true }", "{ profile: fleet, paid: true }", "the fleet has no free minutes"},
		"paid without minutes":   {"max_minutes_per_month: 500", "max_jobs: 5", "it needs max_minutes_per_month for Example"},
		"no label":               {"place: Example, runs_on: example-large", "place: Example", "need the label of a runner there"},
		"a label too many":       {"      - { profile: fleet }", "      - { profile: fleet, runs_on: x }", "a profile is its own label"},
		"a label of another":     {"runs_on: ubuntu-24.04", "runs_on: example-large", "its limit would not count it"},
		"a profile not for it":   {"profiles: [fleet, fleet-release], priority", "profiles: [fleet], priority", `"fleet-release", which is not in its profiles`},
		"shared without a limit": {"    - { place: Example, max_minutes_per_month: 500 }\n", "", "kinds.shared[1]: places that share the jobs need a limit each"},
		"a position of nothing":  {"      - [{ place: GitHub, runs_on: ubuntu-22.04 }, { place: Example, runs_on: example-small }]", "      - []", "has no place"},
		"a misspelled field":     {"runs_on: example-small", "run_on: example-small", "run_on"},
		"counted backwards":      {"counts_as: { example-large: 2 }", "counts_as: { example-large: -2 }", "elsewhere.places[0].counts_as.example-large"},
		"not a number":           {"counts_as: { example-large: 2 }", "counts_as: { example-large: .nan }", "elsewhere.places[0].counts_as.example-large"},
		"no free minutes":        {"free_minutes_per_month: 1250", "free_minutes_per_month: -1", "elsewhere.places[0].free_minutes_per_month: need a number"},
		"free without a number":  {"free_minutes_per_month: 1250", "free_minutes_per_month: some", "some"},
		"not a label":            {"counts_as: { example-large: 2 }", `counts_as: { "[": 2 }`, "elsewhere.places[0].counts_as: need labels"},
		"minutes and no history": {part("history:", "elsewhere:"), "", "it needs history"},
		"nobody looks elsewhere": {part("elsewhere:", "route:"), "", "it needs elsewhere"},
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
	if w := c.Route.Kinds["test"]; len(w) != 3 || w[0].Label() != "ubuntu-24.04" || w[1].Label() != "fleet" || c.Route.Limits[0].MaxMinutes != 2000 || c.Route.Limits[2].MaxJobs != 20 {
		t.Errorf("%+v", c.Route)
	}
	if w := c.Route.Kinds["test"]; w[0].Step != 0 || w[1].Step != 1 || w[2].Step != 2 {
		t.Errorf("places in order: %+v", w)
	}
	if w := c.Route.Kinds["paid"]; len(w) != 2 || w[0].Paid || !w[1].Paid {
		t.Errorf("a place that may be paid: %+v", w)
	}
	if w := c.Route.Kinds["shared"]; len(w) != 3 || w[0].Step != 0 || w[1].Step != 0 || w[2].Step != 1 || w[1].Label() != "example-small" {
		t.Errorf("places that share the jobs: %+v", w)
	}
}
