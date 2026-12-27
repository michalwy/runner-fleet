package status_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestTriggers(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var all status.Triggers
	all.Learn("", status.Trigger{Event: "push"}, now)
	all.Learn("a", status.Trigger{}, now)
	if all.Of("") != (status.Trigger{}) || all.Of("a") != (status.Trigger{}) {
		t.Error("nothing is known yet")
	}
	all.Learn("a", status.Trigger{Event: "pull_request", PR: 12}, now)
	all.Learn("a", status.Trigger{Event: "pull_request", Branch: "fix"}, now) // it is closed, so GitHub does not say its number any more
	if got := all.Of("a"); got != (status.Trigger{Event: "pull_request", Branch: "fix", PR: 12}) {
		t.Errorf("%+v", got)
	}
	for i := range 3 {
		all.Learn(fmt.Sprint("later ", i), status.Trigger{Event: "push"}, now.Add(time.Duration(i)*24*time.Hour))
	}
	if all.Of("a") != (status.Trigger{}) || all.Of("later 1").Event == "" {
		t.Error("what is two days old should be forgotten, and nothing else")
	}
}

func TestTriggerOf(t *testing.T) {
	for _, one := range []struct {
		event, branch string
		want          status.Trigger
		pr            bool
	}{
		{"push", "main", status.Trigger{Event: "push", Branch: "main"}, false},
		{"pull_request_target", "fix", status.Trigger{Event: "pull_request_target", Branch: "fix"}, true},
		{"merge_group", "gh-readonly-queue/release/2/pr-12-0123abcd", status.Trigger{Event: "merge_group", Branch: "release/2", PR: 12}, true},
		{"push", "gh-readonly-queue/main/pr-12-0123abcd", status.Trigger{Event: "push", Branch: "gh-readonly-queue/main/pr-12-0123abcd"}, false},
	} {
		if got := status.TriggerOf(one.event, one.branch); got != one.want || got.ForPR() != one.pr {
			t.Errorf("%s on %s: %+v", one.event, one.branch, got)
		}
	}
}
