package controller_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

// What the agent measured gets to the job, also if its VM goes at once and if the job ended while no controller ran.
func TestUsageOfJobs(t *testing.T) {
	for _, noReuse := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			f := newFleet(t, nil)
			f.profile("fleet", func(p *policy.Profile) {
				if noReuse {
					p.Slots, p.NoReuse = 1, true
				}
			})
			f.uses = cloud.Usage{CPU: 90.5, Memory: 2 << 30, Processes: 2 << 30}
			check := func(ended []status.Job, n int) {
				t.Helper()
				if len(ended) < n {
					t.Fatalf("%d jobs", len(ended))
				}
				for _, j := range ended[:n] {
					if j.Usage != status.Usage(f.uses) {
						t.Errorf("one job for each VM: %t: %s used %+v", noReuse, j.Name, j.Usage)
					}
				}
			}
			stop := f.start()
			f.queue(3, 3*time.Minute)
			f.queue(1, 20*time.Second)
			time.Sleep(10 * time.Minute)
			check(f.status().Ended, 4)
			f.queue(1, 5*time.Minute)
			time.Sleep(4 * time.Minute)
			_ = stop()
			time.Sleep(3 * time.Minute)
			f.start()
			time.Sleep(3 * time.Minute)
			check(f.status().Ended, 1) // those before are in the database, if there is one
		})
	}
}
