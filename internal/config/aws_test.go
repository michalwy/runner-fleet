package config

import (
	"os"
	"strings"
	"testing"
)

// withCloud returns the example with the lines about one more cloud switched on. The machine is the beginning of a type of that cloud.
func withCloud(t *testing.T, cloud, machine string) string {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	on := false
	var text strings.Builder
	for line := range strings.Lines(string(b)) {
		if key, ok := strings.CutPrefix(line, "  # "); ok && key[0] != ' ' || strings.Contains(line, "# - {") {
			on = strings.HasPrefix(key, cloud+":") || strings.Contains(line, "# - { type: "+machine)
		}
		plain := strings.Replace(line, "# ", "", 1)
		if !on || plain == line || !strings.HasPrefix(strings.TrimSpace(line), "#") {
			on, plain = false, line
		}
		text.WriteString(plain)
	}
	return text.String()
}

func TestAWS(t *testing.T) {
	text := withCloud(t, "aws", "m7i")
	c, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	vms := c.Profiles["fleet"].VMs[0]
	if last := vms[2]; last.Cloud() != CloudAWS || last.DiskType != "gp3" || vms[0].Cloud() != CloudGoogle || c.Provider.AWS.DiskGB != 50 || c.Provider.AWS.Image != "runner-fleet" {
		t.Errorf("read wrongly: %+v, %+v", vms, c.Provider.AWS)
	}
	for _, test := range []struct{ old, replacement, want string }{
		{"  max_vms: 4 ", "  max_vms: 9 ", "provider.aws.max_vms"},
		{"# max_vms: 6 ", "max_vms: -1 ", "provider.google.max_vms"},
		{"bucket: example-runner-fleet", "bucket: example.runner", "provider.aws.bucket"},
		{"bucket_region: eu-central-1", "bucket_region: eu-central-1a", "provider.aws.bucket_region"},
		{"instance_profile: runner-fleet-vm", "instance_profile: arn:aws:iam::1:x", "provider.aws.instance_profile"},
		{"role/runner-fleet-schedule", "user/runner-fleet-schedule", "provider.aws.schedule_role"},
		{"type: m7i.xlarge", "type: n4d-standard-4", "profiles.fleet.vms[0][2].type"},
		{"type: m7i.xlarge", "type: CPU-TURIN.4V.16G", "profiles.fleet.vms[0][2].type"},
		{"type: e2-standard-4", "type: m7i.xlarge", "profiles.fleet.vms[1].type"},
		{"zone: eu-central-1a", "zone: eu-central-1a, disk_type: pd-balanced", "profiles.fleet.vms[0][2].disk_type"},
		{"zone: eu-central-1a", "zone: eu-central-1", "profiles.fleet.vms[0][2].zone"},
	} {
		changed := strings.Replace(text, test.old, test.replacement, 1)
		if changed == text {
			t.Fatalf("%q is not in the example", test.old)
		}
		if _, err := Parse([]byte(changed)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: want an error with %q, got %v", test.replacement, test.want, err)
		}
	}
}

func TestZoneOfAnotherCloud(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), "type: e2-standard-4, zone: europe-west1-b", "type: m7i.xlarge, zone: eu-central-1a", 1)
	if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), "provider.aws is missing") {
		t.Errorf("accepted without provider.aws: %v", err)
	}
}
