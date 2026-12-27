package controller_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

// The status says what each job runs for: while it waits and runs, after its end, and after a restart.
func TestTriggers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		stop := f.start()
		pull := &pretend.WorkflowRun{Jobs: []*pretend.Job{{Name: "pull", Label: "fleet", Duration: 5 * time.Minute}}, Event: "pull_request", Branch: "fix", PR: 12, StalePR: 13}
		push := &pretend.WorkflowRun{Jobs: []*pretend.Job{{Name: "push", Label: "fleet", Duration: 5 * time.Minute}}, Event: "push", Branch: "main"}
		f.world.GitHub.Start("example/app", pull)
		f.world.GitHub.Start("example/app", push)
		want := map[string]status.Trigger{"pull": {Event: "pull_request", Branch: "fix", PR: 12}, "push": {Event: "push", Branch: "main"}}
		check := func(when string, n int, all map[string]status.Trigger) {
			t.Helper()
			if len(all) != n {
				t.Errorf("%s: %d jobs", when, len(all))
			}
			for name, got := range all {
				if got != want[name] {
					t.Errorf("%s: %s is for %+v, want %+v", when, name, got, want[name])
				}
			}
		}
		current := func() map[string]status.Trigger {
			all := map[string]status.Trigger{}
			for _, j := range f.status().Current {
				all[j.Name] = j.Trigger
			}
			return all
		}
		ended := func() map[string]status.Trigger {
			all := map[string]status.Trigger{}
			for _, j := range f.status().Ended {
				all[j.Name] = j.Trigger
			}
			return all
		}
		time.Sleep(25 * time.Second)
		check("waiting", 2, current())
		time.Sleep(3 * time.Minute)
		check("running", 2, current())
		f.world.GitHub.Lock()
		pull.PR = 0 // it is closed, and another one is open for the same branch
		f.world.GitHub.Unlock()
		time.Sleep(20 * time.Minute)
		check("ended", 2, ended())
		saved := f.status().Ended
		_ = stop()

		f.start()
		time.Sleep(5 * time.Minute)
		known := want["pull"]
		want["pull"] = status.Trigger{Event: "pull_request", Branch: "fix"}
		check("after a restart", 2, ended())
		want["pull"] = known
		f.last.Remember(status.Past{Jobs: saved})
		check("with the history", 2, ended())
	})
}
