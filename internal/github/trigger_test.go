package github_test

import (
	"encoding/json"
	"testing"

	"github.com/actions/scaleset"

	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

func TestTriggerOfAMessage(t *testing.T) {
	const own = "Example/app/.github/workflows/ci.yml@"
	for _, one := range []struct {
		event, ref string
		want       status.Trigger
	}{
		{"push", own + "refs/heads/feature/a", status.Trigger{Event: "push", Branch: "feature/a"}},
		{"push", own + "refs/tags/v1.2", status.Trigger{Event: "push", Branch: "v1.2"}},
		{"pull_request", own + "refs/pull/12/merge", status.Trigger{Event: "pull_request", PR: 12}},
		{"pull_request_target", own + "refs/heads/main", status.Trigger{Event: "pull_request_target"}}, // where it goes to
		{"merge_group", own + "refs/heads/gh-readonly-queue/main/pr-12-0123abcd", status.Trigger{Event: "merge_group", Branch: "main", PR: 12}},
		{"push", "example/shared/.github/workflows/ci.yml@refs/heads/v3", status.Trigger{Event: "push"}},
		{"push", own + "0123abcd", status.Trigger{Event: "push"}},
		{"", "", status.Trigger{}},
	} {
		if got := github.TriggerOf(scaleset.JobMessageBase{EventName: one.event, JobWorkflowRef: one.ref, OwnerName: "example", RepositoryName: "app"}); got != one.want {
			t.Errorf("%s, %s: %+v", one.event, one.ref, got)
		}
	}
}

func TestTriggerOfARun(t *testing.T) {
	for _, one := range []struct {
		run  string
		want status.Trigger
	}{
		{`{"event":"push","head_branch":"fix","head_sha":"a","pull_requests":[{"number":12,"head":{"sha":"a"}}]}`, status.Trigger{Event: "push", Branch: "fix"}},
		{`{"event":"pull_request","head_branch":"fix","head_sha":"a","pull_requests":[{"number":13,"head":{"sha":"b"}},{"number":12,"head":{"sha":"a"}}]}`, status.Trigger{Event: "pull_request", Branch: "fix", PR: 12}},
		{`{"event":"pull_request","head_branch":"fix","head_sha":"a","pull_requests":[{"number":13,"head":{"sha":"b"}}]}`, status.Trigger{Event: "pull_request", Branch: "fix"}}, // of an older one
		{`{"event":"pull_request","head_branch":"fix","pull_requests":[{"number":13}]}`, status.Trigger{Event: "pull_request", Branch: "fix"}},
		{`{"event":"schedule","head_branch":"main","head_sha":"a","pull_requests":null}`, status.Trigger{Event: "schedule", Branch: "main"}},
		{`{}`, status.Trigger{}},
	} {
		var run github.Run
		if err := json.Unmarshal([]byte(one.run), &run); err != nil {
			t.Fatal(err)
		}
		if got := run.Trigger(); got != one.want {
			t.Errorf("%s: %+v", one.run, got)
		}
	}
}
