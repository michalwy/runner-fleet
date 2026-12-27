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
	for _, kind := range []string{"CPU.4V.16G", "1V100.6V", "8H100.80S.176V", "1RTXPRO6000.30V"} { // as in Verda's own libraries
		if _, err := Parse([]byte(strings.Replace(text, "CPU-TURIN.4V.16G", kind, 1))); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	for _, zone := range []string{"FIN-01", "ICE-01", "US-01", "us-southwest-1", "eu-north-12"} {
		if c, err := Parse([]byte(strings.Replace(text, "zone: FIN-03", "zone: "+zone, 1))); err != nil || c.Profiles["fleet"].VMs[0][2].Cloud() != CloudVerda {
			t.Errorf("%s: %v", zone, err)
		}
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
		{"type: CPU-TURIN.4V.16G", "type: n4d-standard-4", "profiles.fleet.vms[0][2].type"},
		{"type: CPU-TURIN.4V.16G", "type: m7i.xlarge", "profiles.fleet.vms[0][2].type"},
		{"type: e2-standard-4", "type: CPU-TURIN.4V.16G", "profiles.fleet.vms[1].type"},
		{"zone: FIN-03", "zone: FIN-03, disk_type: gp3", "profiles.fleet.vms[0][2].disk_type"},
		{"type: CPU-TURIN.4V.16G, zone: FIN-03", "type: m7i.xlarge, zone: us-southwest-1", "profiles.fleet.vms[0][2].zone: us-southwest-1 is no zone of AWS"},
		{"type: CPU-TURIN.4V.16G, zone: FIN-03", "type: n4d-standard-4, zone: us-southwest-1", "profiles.fleet.vms[0][2].type"},
		{"zone: FIN-03", "zone: us-southwest-1a", "provider.aws is missing"},
		{"zone: FIN-03", "zone: us-southwest1", "profiles.fleet.vms[0][2].zone"},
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
