package policy

import (
	"testing"
	"time"
)

func TestChanges(t *testing.T) {
	file := Settings{MaxVMs: 8, SoftMaxWait: 15 * time.Minute, Profiles: map[string]Profile{
		"fleet": {IdleTimeout: 5 * time.Minute, WaitForSlot: Forever}, "release": {IdleTimeout: 90 * time.Second},
		"two": {Variants: map[string]Variant{"cheap": {}, "fast": {Soft: SoftLimit{MaxVMs: new(3), MaxWait: new(5 * time.Minute)}}}},
	}}
	const idle, wait, cheap = "profiles.fleet.idle_timeout", "profiles.fleet.wait_for_slot", "profiles.two.variants.cheap.soft_max_vms"
	for _, test := range []struct {
		name, value, want string
		works             bool
	}{
		{"limits.soft_max_vms", "2", "2", true},
		{"limits.soft_max_vms", "8", "8", true},
		{"limits.soft_max_vms", "0", "", true},
		{"limits.soft_max_vms", "9", "", false}, // the hard limit stays
		{"limits.soft_max_vms", "-1", "", false},
		{"limits.soft_max_vms", "two", "", false},
		{"limits.soft_max_wait", "10m", "10m", true},
		{"limits.soft_max_wait", "15m", "", true},
		{"limits.soft_max_wait", "-1m", "", false},
		{idle, "2m", "2m", true},
		{idle, "120s", "2m", true},
		{idle, "12h", "12h", true},
		{idle, "1h10m", "1h10m", true},
		{idle, "1h0m5s", "1h0m5s", true},
		{idle, "5m0s", "", true}, // as in the file
		{idle, "0s", "", false},
		{idle, "-5m", "", false},
		{idle, "5", "", false},
		{idle, "forever", "", false},
		{wait, "forever", "", true},
		{wait, "0s", "0s", true},
		{wait, "10m", "10m", true},
		{wait, "-1s", "", false},
		{"profiles.other.idle_timeout", "2m", "", false},
		{"profiles.fleet.max_age", "1000h", "", false},
		{"limits.max_vms", "100", "", false},
		{"profiles.fleet.soft_max_vms", "2", "2", true},
		{"profiles.fleet.soft_max_vms", "default", "", true},
		{"profiles.fleet.soft_max_vms", "0", "0", true}, // not the same as default
		{cheap, "0", "0", true},
		{cheap, "9", "", false},
		{cheap, "", "", false},
		{"profiles.two.variants.fast.soft_max_vms", "default", "default", true},
		{"profiles.two.variants.fast.soft_max_vms", "3", "", true},
		{"profiles.two.variants.fast.soft_max_wait", "60s", "1m", true},
		{"profiles.two.variants.fast.soft_max_wait", "0s", "", false},
		{"profiles.two.variants.none.soft_max_vms", "1", "", false},
		{"profiles.two.soft_max_vms", "1", "", false}, // it has variants
	} {
		if got, err := file.Change(test.name, test.value); got != test.want || (err == nil) != test.works {
			t.Errorf("%s = %s: %q, %v", test.name, test.value, got, err)
		}
	}
	now, wrong := file.With(map[string]string{idle: "2m", wait: "soon", "limits.max_vms": "100"})
	if p := now.Profiles["fleet"]; p.IdleTimeout != 2*time.Minute || p.WaitForSlot != Forever || now.MaxVMs != 8 || len(wrong) != 2 || wrong[wait] == nil {
		t.Errorf("%+v, wrong: %v", now, wrong)
	}
	if file.Profiles["fleet"].IdleTimeout != 5*time.Minute {
		t.Error("the settings of the file have changed too")
	}
	both, wrong := file.With(map[string]string{"limits.soft_max_vms": "1", cheap: "4", "profiles.two.variants.fast.soft_max_vms": "default"})
	for variant, want := range map[string]int{"cheap": 4, "fast": 1} {
		if got, _ := both.SoftOf("two", variant); got != want || len(wrong) != 0 {
			t.Errorf("the soft limit of %s is %d, want %d; wrong: %v", variant, got, want, wrong)
		}
	}
	if got, _ := file.SoftOf("two", "cheap"); got != 0 {
		t.Errorf("the soft limit of the file has changed too: %d", got)
	}
	for i, s := range now.Changeable() {
		if before := file.Changeable()[i]; s.Name != before.Name || (s.Value != before.Value) != (s.Name == idle) {
			t.Errorf("%+v, in the file %+v", s, before)
		}
	}
}
