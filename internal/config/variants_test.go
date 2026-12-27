package config

import (
	"strings"
	"testing"
)

const withVariants = `
fleet: example
github: { app_id: 1, private_key_file: key.pem }
provider: { google: { project: my-ci-project, subnet: ci, image: projects/my-ci-project/global/images/family/runner-fleet } }
limits: { max_vms: 8, max_vm_hours_per_day: 100 }
profiles:
  fleet:
    default_variant: cheap
    variants:
      cheap:
        slots: 2
        job_memory: 6g
        vms: [ { type: e2-standard-4, zone: europe-west1-b, spot: true } ]
      fast:
        slots: 3
        job_memory: 5g
        docker_memory: 3g
        vms: [ { type: n4d-standard-4, zone: europe-west1-b, disk_type: hyperdisk-balanced } ]
choices:
  kubernetes: { config_map: runner-fleet-choices }
repositories:
  - { name: example/app, profiles: [fleet] }
status:
  listen: ":8080"
  password_file: password
`

func TestVariants(t *testing.T) {
	c, err := Parse([]byte(withVariants))
	if err != nil {
		t.Fatal(err)
	}
	all := c.Profiles["fleet"].All()
	if len(all) != 2 || all["fast"].Slots != 3 || all["cheap"].VMs[0][0].DiskType != "pd-balanced" || c.Choices.Kubernetes.ConfigMap != "runner-fleet-choices" {
		t.Errorf("read wrongly: %+v", all)
	}
	c, err = Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if all := c.Profiles["fleet"].All(); len(all) != 1 || all[""].Slots != 2 {
		t.Errorf("without variants: %+v", all)
	}

	only := strings.Replace(withVariants, "choices:\n  kubernetes: { config_map: runner-fleet-choices }\n", "", 1) + "  login_to_read: true\n"
	if c, err := Parse([]byte(only)); err != nil || !c.Status.LoginToRead {
		t.Errorf("a login only to look: %v", err)
	}

	for _, bad := range []struct{ old, new, message string }{
		{"default_variant: cheap", "default_variant: slow", "profiles.fleet.default_variant"},
		{"    default_variant: cheap\n", "", "profiles.fleet.default_variant"},
		{"default_variant: cheap", "default_variant: cheap\n    slots: 2", "belong into each of the variants"},
		{"slots: 3", "slots: 0", "profiles.fleet.variants.fast.slots"},
		{"      fast:", "      Fast One:", "need a name"},
		{"{ config_map: runner-fleet-choices }", "{ config_map: Bad_Name }", "choices.kubernetes.config_map"},
		{"kubernetes: { config_map: runner-fleet-choices }", "file: { path: '' }", "choices.file.path"},
		{"kubernetes: { config_map: runner-fleet-choices }", "file: { path: a }\n  kubernetes: { config_map: a }", "exactly one"},
		{"choices:\n  kubernetes: { config_map: runner-fleet-choices }\n", "", "status.password_file"},
		{"password_file: password", "login_to_read: true", "status.login_to_read"},
	} {
		text := strings.Replace(withVariants, bad.old, bad.new, 1)
		if text == withVariants {
			t.Fatalf("%q is not in the configuration", bad.old)
		}
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), bad.message) {
			t.Errorf("%q instead of %q: %v, want %q", bad.new, bad.old, err, bad.message)
		}
	}
}
