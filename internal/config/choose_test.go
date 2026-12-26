package config

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func TestChooseBy(t *testing.T) {
	file, err := os.ReadFile("testdata/earlier/all-fields.yaml")
	if err != nil {
		t.Fatal(err)
	}
	with := func(changes ...string) (*Config, error) {
		return Parse([]byte(strings.NewReplacer(changes...).Replace(string(file))))
	}
	c, err := with("        similar: 0.05\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Policy().Profiles["fleet"].Variants["fast"].Choose.Similar; got != similar {
		t.Errorf("similar is %g without the setting", got)
	}
	if c, err = with("similar: 0.05", "similar: 0"); err != nil || c.Policy().Profiles["fleet"].Variants["fast"].Choose.Similar != 0 {
		t.Errorf("similar: 0 does not stay: %v", err)
	}
	fast := c.Profiles["fleet"].Variants["fast"]
	if vm := fast.VMs[0][0]; vm.JobTime != 0.8 || vm.Price != 0.2 || c.Provider.ExtraPrice(&vm) != 0.01 {
		t.Errorf("read wrongly: %+v", vm)
	}

	for _, test := range []struct{ old, text, want string }{
		{"choose_by: time", "choose_by: luck", "profiles.fleet.variants.fast.choose_by: "},
		{"        choose_by: time\n", "", "profiles.fleet.variants.fast: max_price and similar need choose_by"},
		{", job_time: 0.8", "", "profiles.fleet.variants.fast.vms[0].job_time: missing"},
		{"job_time: 0.8", "job_time: -1", "profiles.fleet.variants.fast.vms[0].job_time: need"},
		{", price: 0.2", "", "profiles.fleet.variants.fast.vms[0].price: missing"},
		{"price: 0.2", "price: .nan", "profiles.fleet.variants.fast.vms[0].price: need"},
		{"similar: 0.05", "similar: 5", "profiles.fleet.variants.fast.similar: "},
		{"max_price: 0.5", "max_price: -1", "profiles.fleet.variants.fast.max_price: "},
		{"extra_price: 0.01", "extra_price: -1", "provider.google.extra_price: "},
		{"    default_variant: cheap\n", "    default_variant: cheap\n    choose_by: cost\n", "profiles.fleet: choose_by, max_price and similar belong"},
	} {
		if _, err := with(test.old, test.text); err == nil || !strings.HasPrefix(err.Error(), test.want) {
			t.Errorf("%q: %v, want %q", test.text, err, test.want)
		}
	}
}

// TestSameMachine uses the words of docs/cost.md: one kind of machine in several zones, without repeating what was measured.
func TestSameMachine(t *testing.T) {
	var tiers []Tier
	text := `
- &large { type: m7i.2xlarge, zone: us-east-1a, spot: true, slots: 4, job_time: 1.5 }
- { <<: *large, zone: us-east-1b }
- [{ <<: *large, zone: us-east-1c }, { <<: *large, zone: us-east-1d, slots: 2, job_time: 1 }]
`
	if err := yaml.Load([]byte(text), &tiers, yaml.WithKnownFields()); err != nil {
		t.Fatal(err)
	}
	vm := VM{Type: "m7i.2xlarge", Zone: "us-east-1b", Spot: true, Slots: 4, JobTime: 1.5}
	if tiers[1][0] != vm {
		t.Errorf("got %+v", tiers[1][0])
	}
	vm.Zone, vm.Slots, vm.JobTime = "us-east-1d", 2, 1
	if tiers[2][1] != vm {
		t.Errorf("got %+v", tiers[2][1])
	}
}
