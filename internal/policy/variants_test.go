package policy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestVariants(t *testing.T) {
	settings := Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]Profile{"fleet": {
		IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, Default: "cheap",
		Variants: map[string]Variant{"cheap": {Slots: 2}, "fast": {Slots: 1}},
	}}}
	of := func(variant string, v VM) VM { v.Variant = variant; return v }
	const hour = time.Hour
	fast := Choice{Variant: "fast"}
	for _, test := range []struct {
		name    string
		choice  Choice
		unknown bool
		wanted  int
		vms     []VM
		want    string
	}{
		{"the default", Choice{}, false, 2, nil, "create cheap, capacity 8"},
		{"a choice", fast, false, 2, nil, "create fast, create fast, capacity 4"},
		{"a choice with an end", Choice{"fast", noon.Add(1)}, false, 1, nil, "create fast, capacity 4"},
		{"a choice that has ended", Choice{"fast", noon}, false, 1, nil, "create cheap, capacity 8"},
		{"a choice that nobody knows", Choice{Variant: "gone"}, false, 1, nil, "create cheap, capacity 8"},
		{"an old VM gets no new job", fast, false, 2, []VM{of("cheap", machine("a", Ready, hour, busy))}, "create fast, capacity 4"},
		{"an old VM goes after its last job", fast, false, 0, []VM{of("cheap", machine("a", Ready, hour))}, "delete a (variant fast is active), capacity 4"},
		{"one that starts goes at once", fast, false, 1, []VM{of("cheap", machine("a", Starting, 0))},
			"create fast, delete a (variant fast is active), capacity 4"},
		{"but not if it may have a job", fast, false, 1, []VM{of("cheap", machine("a", Starting, 0, busy))}, "capacity 4"},
		{"max_vms counts both", fast, false, 9, []VM{
			of("cheap", machine("a", Ready, hour, busy)), of("cheap", machine("b", Ready, hour, busy)), of("cheap", machine("c", Ready, hour, busy)),
		}, "create fast, capacity 4"},
		{"after a switch back the VM is used again", Choice{}, false, 2, []VM{of("cheap", machine("a", Ready, hour, busy))}, "start a, capacity 8"},
		{"a VM from the time before the variants", Choice{}, false, 0, []VM{machine("a", Ready, hour)}, "delete a (variant cheap is active), capacity 8"},
		{"not known: the default, but nothing goes", Choice{}, true, 2, []VM{of("fast", machine("a", Ready, hour, busy, busy))}, "capacity 8"},
		{"not known: what exists is used", Choice{}, true, 1, []VM{of("fast", machine("a", Ready, hour))}, "start a, capacity 8"},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := State{
				Now: noon, Queues: []Queue{{Profile: "fleet", Wanted: test.wanted}}, VMs: test.vms,
				Choices: map[string]Choice{"fleet": test.choice}, ChoicesUnknown: test.unknown,
				Candidates: []Candidate{{ID: CandidateID{"fleet", "cheap", 0}}, {ID: CandidateID{"fleet", "fast", 0}}},
			}
			d := Decide(settings, now)
			var got []string
			for _, a := range d.Start {
				got = append(got, "start "+a.VM)
			}
			for _, a := range d.Create {
				got = append(got, "create "+a.Candidate.Variant)
			}
			for _, a := range d.Delete {
				got = append(got, fmt.Sprintf("delete %s (%s)", a.VM, a.Reason))
			}
			got = append(got, fmt.Sprintf("capacity %d", d.Capacity[0]))
			if got := strings.Join(got, ", "); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
