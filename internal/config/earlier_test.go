package config

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

// A configuration of an earlier version works unchanged and means the same: docs/design.md, "Earlier versions". If this test fails, change the
// code and not the files or what is expected here.
func TestEarlierVersions(t *testing.T) {
	want := map[string]policy.Settings{
		"first.yaml": {
			MaxVMs: 8, MaxVMHours: 100,
			SoftMaxWait: 15 * time.Minute, // means nothing without SoftMaxVMs
			Profiles: map[string]policy.Profile{
				"fleet": {Slots: 2, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, Variants: map[string]policy.Variant{}},
			},
		},
		"all-fields.yaml": {
			MaxVMs: 8, MaxVMHours: 100, SoftMaxVMs: 2, SoftMaxWait: 20 * time.Minute, MaxVMsIn: map[string]int{"google": 6, "aws": 4, "verda": 3},
			Profiles: map[string]policy.Profile{
				"fleet": {
					IdleTimeout: 2 * time.Minute, MaxAge: 6 * time.Hour, WaitForSlot: policy.Forever,
					Variants: map[string]policy.Variant{"cheap": {Slots: 2}, "fast": {Slots: 3, Choose: policy.Choose{By: policy.ByTime, MaxPrice: 0.5, Similar: 0.05}, Soft: policy.SoftLimit{MaxVMs: new(3), MaxWait: new(5 * time.Minute)}}}, Default: "cheap",
				},
				"fleet-release": {
					Slots: 1, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, WaitForSlot: 10 * time.Minute, Soft: policy.SoftLimit{MaxVMs: new(0)},
					Variants: map[string]policy.Variant{},
				},
				"fleet-fresh": {Slots: 1, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, NoReuse: true, Variants: map[string]policy.Variant{}},
			},
		},
	}
	files, err := filepath.Glob("testdata/earlier/*.yaml")
	if err != nil || len(files) != len(want) {
		t.Fatalf("%d files for %d expectations, %v", len(files), len(want), err)
	}
	for _, file := range files {
		c, err := Load(file)
		if err != nil {
			t.Errorf("not accepted any more: %v", err)
			continue
		}
		if got := c.Policy(); !reflect.DeepEqual(got, want[filepath.Base(file)]) {
			t.Errorf("%s has another meaning:\n%+v\nwant\n%+v", file, got, want[filepath.Base(file)])
		}
	}

	c, err := Load("testdata/earlier/first.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["fleet"]
	if c.Choices != nil || c.Status != nil || c.Provider.Google.DiskGB != 50 || p.DockerMemory != 0 || *p.MaxRetries != 3 || p.VMs[2][0].DiskType != "pd-balanced" {
		t.Errorf("other defaults: %+v", c)
	}
}
