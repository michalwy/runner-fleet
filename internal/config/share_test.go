package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestShare has VMs of one variant that are shared in another way than the variant says.
func TestShare(t *testing.T) {
	c, err := Load("testdata/earlier/all-fields.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	release := c.Profiles["fleet-release"].Variant
	for tier, vm := range release.Candidates() {
		s := release.Share(vm)
		got = append(got, fmt.Sprintf("%d: %d of %dm with %dm", tier, s.Slots, s.JobMemory>>20, s.DockerMemory>>20))
	}
	want := "1: 1 of 12288m with 512m, 2: 1 of 12288m with 512m, 2: 1 of 12288m with 512m, 2: 3 of 10240m with 0m"
	if all := strings.Join(got, ", "); all != want {
		t.Errorf("got %s\nwant %s", all, want)
	}
}

func TestWrongShare(t *testing.T) {
	file, err := os.ReadFile("testdata/earlier/all-fields.yaml")
	if err != nil {
		t.Fatal(err)
	}
	const line, at = "slots: 3, job_memory: 10g, docker_memory: 0m", "profiles.fleet-release.vms[1][2]."
	for text, want := range map[string]string{
		"slots: 33":                         "slots",
		"slots: -1":                         "slots",
		"job_memory: 100m":                  "job_memory",
		"job_memory: 600m":                  "docker_memory", // the variant's 512m do not fit in
		"job_memory: 4g, docker_memory: 4g": "docker_memory",
	} {
		_, err := Parse([]byte(strings.Replace(string(file), line, text, 1)))
		if err == nil || !strings.HasPrefix(err.Error(), at+want+": ") {
			t.Errorf("%s: %v, want one about %s", text, err, want)
		}
	}
}
