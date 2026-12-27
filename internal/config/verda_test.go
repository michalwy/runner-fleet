package config

import (
	"strings"
	"testing"
	"time"
)

func TestVerda(t *testing.T) {
	text := withCloud(t, "verda", "CPU")
	c, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	v, vm := c.Provider.Verda, c.Profiles["fleet"].VMs[0][2]
	if vm.Cloud() != CloudVerda || vm.DiskType != "NVMe" || c.Provider.AWS != nil || v.DiskGB != 50 || c.Policy().MaxVMsIn[CloudVerda] != 3 || c.MaxAge() != 12*time.Hour {
		t.Errorf("read wrongly: %+v, %+v", vm, v)
	}
	var short strings.Builder // without what has a default
	for line := range strings.Lines(text) {
		if !strings.Contains(line, "bundle:") && !strings.Contains(line, "24.04") && !strings.Contains(line, "min_balance:") && !strings.Contains(line, "guard_within:") {
			short.WriteString(line)
		}
	}
	if c, err := Parse([]byte(short.String())); err != nil {
		t.Error(err)
	} else if d := c.Provider.Verda; d.Bundle != v.Bundle || d.Image != v.Image || *d.MinBalance != *v.MinBalance || *d.GuardWithin != *v.GuardWithin {
		t.Errorf("the example tells other defaults: %+v", d)
	}
	for _, test := range []struct{ old, replacement, want string }{
		{"  max_vms: 3 ", "  max_vms: 9 ", "provider.verda.max_vms"},
		{"client_secret_file: /run/secrets/verda-client-secret", "client_secret_file: ''", "provider.verda.client_secret_file"},
		{"access_key_file: /run", "# /run", "provider.verda.access_key_file"},
		{"bucket: example-fleet-verda", "bucket: s3://example", "provider.verda.bucket"},
		{"https://objects", "http://objects", "provider.verda.bucket_endpoint"},
		{"bucket_region: eu-north-3", "bucket_region: ''", "provider.verda.bucket_region"},
		{"bundle: runner-fleet/bundle", "bundle: /bundle", "provider.verda.bundle"},
		{"min_balance: 10", "min_balance: -1", "provider.verda.min_balance"},
		{"guard_within: 1h", "guard_within: 1m", "provider.verda.guard_within"},
		{"disk_gb: 50                # default 50, at least 30", "disk_gb: 20", "provider.verda.disk_gb"},
		{"type: CPU.4V.16G", "type: n4d-standard-4", "profiles.fleet.vms[0][2].type"},
		{"zone: FIN-03", "zone: FIN-03, disk_type: gp3", "profiles.fleet.vms[0][2].disk_type"},
		{"zone: FIN-03", "zone: FIN", "profiles.fleet.vms[0][2].zone"},
		{"max_age: 12h", "max_age: 168h", "profiles.fleet.max_age: need at most 160h"},
	} {
		changed := strings.Replace(text, test.old, test.replacement, 1)
		if changed == text {
			t.Fatalf("%q is not in the example", test.old)
		}
		if _, err := Parse([]byte(changed)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: want an error with %q, got %v", test.replacement, test.want, err)
		}
	}
	for _, off := range []string{"min_balance: 0", "guard_within: 0s"} {
		key, _, _ := strings.Cut(off, ":")
		before, after, _ := strings.Cut(text, key+": ")
		_, rest, _ := strings.Cut(after, " ")
		if c, err := Parse([]byte(before + off + " " + rest)); err != nil || *c.Provider.Verda.MinBalance != 0 && *c.Provider.Verda.GuardWithin != 0 {
			t.Errorf("%s: %v", off, err)
		}
	}
}
