package status_test

import (
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// The reason why jobs wait fits in one line. All of it is in Obstacles.
func TestReason(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fleet := func(change func(f *status.Fleet)) status.Fleet {
		kind := status.Candidate{Machine: status.Machine{Cloud: "google", Type: "slow-8"}}
		f := status.Fleet{
			Now: now, Active: true, MaxVMs: 8, MaxVMHours: 40,
			Clouds:   []status.Cloud{{Name: "google", Answered: now}},
			Profiles: []status.Profile{{Name: "fleet", Variants: []status.Variant{{SoftMaxVMs: 2, SoftMaxWait: 15 * time.Minute, Candidates: []status.Candidate{kind}}}}},
			Queues:   []status.Queue{{Repository: "example/app", Profile: "fleet", Listening: true, Waiting: 2, Held: 1}, {Repository: "example/shop", Profile: "fleet", Listening: true}},
		}
		if change != nil {
			change(&f)
		}
		return f
	}
	for want, change := range map[string]func(f *status.Fleet){
		"3 jobs wait, for a VM": nil,
		"1 job waits, for a VM": func(f *status.Fleet) { f.Queues[0].Waiting = 0 },
		"":                      func(f *status.Fleet) { f.Queues[0].Waiting, f.Queues[0].Held = 0, 0 },
		"3 jobs wait, soft limit of 2 VMs, a new one after 15m": func(f *status.Fleet) { f.Queues[0].AtSoftLimit = 3 },
		"3 jobs wait, for a slot of the others":                 func(f *status.Fleet) { f.Queues[0].ForSlot = 1 },
		"3 jobs wait, a VM starts": func(f *status.Fleet) {
			f.Queues[0].AtSoftLimit = 1
			f.VMs = []status.VM{{Profile: "fleet", State: status.Starting, Slots: 2}}
		},
		"3 jobs wait, a runner starts":                     func(f *status.Fleet) { f.VMs = []status.VM{{Profile: "fleet", State: status.Ready, Slots: 2}} },
		"3 jobs wait, the VM hours of the day are used up": func(f *status.Fleet) { f.VMHours, f.AssumedHours = 31, 9 },
		"3 jobs wait, the limit of 8 VMs is reached":       func(f *status.Fleet) { f.VMs = make([]status.VM, 8) },
		"3 jobs wait, no kind of VM is left to try": func(f *status.Fleet) {
			f.Profiles[0].Variants[0].Candidates[0].AloneUntil = now.Add(time.Minute)
		},
		"not every repository has a session with GitHub": func(f *status.Fleet) { f.Queues = []status.Queue{{Repository: "example/app", Profile: "fleet"}} },
		"google does not answer": func(f *status.Fleet) {
			f.Queues, f.Clouds[0].Problem = nil, "no token"
		},
		"This controller decides nothing now": func(f *status.Fleet) { f.Active = false },
		"This controller waits until GitHub lets it take over": func(f *status.Fleet) {
			f.Active, f.WaitsFor, f.AssumedHours = false, "example/app (fleet)", 80
		},
		"fleet: 3 jobs wait, for a VM · large: 1 job waits, for a VM": func(f *status.Fleet) {
			f.Profiles = append(f.Profiles, status.Profile{Name: "large", Variants: f.Profiles[0].Variants})
			f.Queues = append(f.Queues, status.Queue{Repository: "example/app", Profile: "large", Listening: true, Waiting: 1})
		},
	} {
		f := fleet(change)
		if got := f.Reason(); got != want || (got == "") != (len(f.Obstacles()) == 0) {
			t.Errorf("%q, want %q\nin full: %q", got, want, f.Obstacles())
		}
	}
}
