package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

func TestReadGroup(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readGroup(dir); err == nil {
		t.Error("a container that is gone has counters")
	}
	write("memory.stat", "anon 1000\nfile 900\nkernel 70\nkernel_stack 20\npagetables 10\nshmem 300\nslab_reclaimable 40\nslab_unreclaimable 5\nslab 45\n")
	first, err := readGroup(dir)
	if want := (sample{processes: 1035, files: 300}); err != nil || first != want {
		t.Errorf("only the memory: %+v, %v", first, err)
	}
	write("cpu.stat", "usage_usec 2500000\nuser_usec 2000000\nsystem_usec 500000\nnr_throttled 0\n")
	write("cpu.pressure", "some avg10=0.00 avg60=0.00 avg300=0.00 total=1500000\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=700000\n")
	write("memory.peak", "5000\n")
	write("io.stat", "8:0 rbytes=1 wbytes=4096 rios=1 wios=1 dbytes=0 dios=0\n259:0 rbytes=7 wbytes=100 rios=1 wios=1 dbytes=0 dios=0\n7:1 \n")
	write("memory.stat", "anon 200\nshmem 800\n")
	second, err := readGroup(dir)
	if want := (sample{cpu: 2.5, cpuWait: 1.5, processes: 200, files: 800, most: 5000, written: 4196}); err != nil || second != want {
		t.Errorf("everything: %+v, %v", second, err)
	}
	if got, want := add(add(cloud.Usage{}, first, true), second, true), (cloud.Usage{CPU: 2.5, CPUWait: 1.5, Memory: 1335, Processes: 1035, Files: 800, WithCache: 5000, Written: 4196}); got != want {
		t.Errorf("together: %+v", got)
	}
	if got, want := add(cloud.Usage{}, second, false), (cloud.Usage{CPU: 2.5, CPUWait: 1.5, WithCache: 5000, Written: 4196}); got != want {
		t.Errorf("from the middle on: %+v", got)
	}
}

func TestGroupOf(t *testing.T) {
	for groups, want := range map[string]string{
		"0::/system.slice/docker-abc.scope\n":            "/sys/fs/cgroup/system.slice/docker-abc.scope",
		"0::/system.slice/docker-abc.scope/init.scope\n": "/sys/fs/cgroup/system.slice/docker-abc.scope",
		"1:name=systemd:/x\n0::/docker/abc/a/b\n":        "/sys/fs/cgroup/docker/abc",
		"0::/system.slice/docker.service\n":              "",
		"4:memory:/docker/abc\n":                         "",
	} {
		if got, err := groupOf(groups, "abc"); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q, %v", groups, got, err)
		}
	}
	if got, err := groupOf("0::/a\n", ""); err == nil {
		t.Errorf("without a name: %s", got)
	}
}
