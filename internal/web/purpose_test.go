package web

import (
	"testing"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestPurpose(t *testing.T) {
	const run = "https://github.com/example/app/actions/runs/7"
	for _, one := range []struct {
		trigger status.Trigger
		run     string
		want    purpose
	}{
		{status.Trigger{}, run, purpose{}},
		{status.Trigger{Branch: "main"}, run, purpose{}},
		{status.Trigger{Event: "push", Branch: "v1.2"}, run, purpose{"v1.2", "Push to v1.2", ""}},
		{status.Trigger{Event: "push"}, run, purpose{"push", "Event push", ""}},
		{status.Trigger{Event: "schedule", Branch: "main"}, run, purpose{"schedule", "By schedule on main", ""}},
		{status.Trigger{Event: "workflow_dispatch", Branch: "fix"}, run, purpose{"manual", "Started by hand on fix", ""}},
		{status.Trigger{Event: "repository_dispatch"}, run, purpose{"repository dispatch", "Event repository dispatch", ""}},
		{status.Trigger{Event: "pull_request", PR: 12}, "", purpose{"PR 12", "Pull request 12", ""}},
		{status.Trigger{Event: "pull_request_target", Branch: "fix", PR: 12}, run, purpose{"PR 12", "Pull request 12 from fix", "https://github.com/example/app/pull/12"}},
		{status.Trigger{Event: "merge_group", Branch: "main", PR: 12}, run, purpose{"PR 12", "Pull request 12 in the merge queue of main", "https://github.com/example/app/pull/12"}},
		{
			status.Trigger{Event: "pull_request", Branch: "fix/a&b"}, run,
			purpose{"PR", "A pull request from fix/a&b. GitHub did not say its number, so the link searches for it", "https://github.com/example/app/pulls?q=is%3Apr+head%3Afix%2Fa%26b"},
		},
		{status.Trigger{Event: "pull_request"}, run, purpose{"PR", "A pull request. GitHub did not say its number", ""}},
	} {
		if got := purposeOf(one.trigger, one.run); got != one.want {
			t.Errorf("%+v: %+v, want %+v", one.trigger, got, one.want)
		}
	}
}
