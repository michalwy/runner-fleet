package web_test

import (
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/status"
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
