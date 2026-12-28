package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// sampleEvery is how often the counters of a container are read. They vanish with the container, and of the memory of the processes the kernel
// remembers no highest value. It takes some small files in memory, and no disk.
const sampleEvery = 2 * time.Second

const cgroups = "/sys/fs/cgroup"

// sample is what the kernel says about a container at one moment. What it does not say is 0.
type sample struct {
	cpu, cpuWait     float64 // seconds since the container began
	processes, files int64   // bytes now
	most, written    int64   // since the container began
}

// readGroup reads the counters of a cgroup, with everything in it. Only the memory has to be there: the rest depends on the kernel.
func readGroup(dir string) (s sample, err error) {
	memory, err := pairs(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return s, err
	}
	// What the kernel cannot take back. The rest of its own memory is a cache, like that of the files on the disk.
	for _, name := range []string{"anon", "kernel_stack", "pagetables", "sec_pagetables", "percpu", "sock", "vmalloc", "slab_unreclaimable"} {
		s.processes += memory[name]
	}
	s.files = memory["shmem"]
	if cpu, err := pairs(filepath.Join(dir, "cpu.stat")); err == nil {
		s.cpu = float64(cpu["usage_usec"]) / 1e6
	}
	if b, err := os.ReadFile(filepath.Join(dir, "cpu.pressure")); err == nil {
		s.cpuWait = float64(sum(string(b), "some", "total=")) / 1e6
	}
	if b, err := os.ReadFile(filepath.Join(dir, "memory.peak")); err == nil {
		s.most, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "io.stat")); err == nil {
		s.written = sum(string(b), "", "wbytes=")
	}
	return s, nil
}

// pairs reads a file with a name and a number in each line.
func pairs(file string) (map[string]int64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	all := map[string]int64{}
	for line := range strings.Lines(string(b)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			all[name] = n
		}
	}
	return all, nil
}

// sum adds the numbers after a key in all lines that begin with a word.
func sum(text, word, key string) (n int64) {
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(line, word) {
			continue
		}
		for _, field := range strings.Fields(line) {
			if value, ok := strings.CutPrefix(field, key); ok {
				one, _ := strconv.ParseInt(value, 10, 64)
				n += one
			}
		}
	}
	return n
}

// add takes a later sample into account. The highest values of the moment count only if somebody looked from the beginning.
func add(u cloud.Usage, s sample, whole bool) cloud.Usage {
	u.CPU, u.CPUWait = max(u.CPU, s.cpu), max(u.CPUWait, s.cpuWait)
	u.WithCache, u.Written = max(u.WithCache, s.most), max(u.Written, s.written)
	if whole {
		u.Processes, u.Files, u.Memory = max(u.Processes, s.processes), max(u.Files, s.files), max(u.Memory, s.processes+s.files)
	}
	return u
}

// groupOf finds the cgroup of a container by a process in it, which may be in a group within that of the container.
func groupOf(processGroups, id string) (string, error) {
	for line := range strings.Lines(processGroups) {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok {
			continue
		}
		if i := strings.Index(path, id); id != "" && i >= 0 {
			end := len(path)
			if slash := strings.IndexByte(path[i:], '/'); slash >= 0 {
				end = i + slash
			}
			return filepath.Join(cgroups, path[:end]), nil
		}
	}
	return "", errors.New("the container has no cgroup of its own")
}

// measured is what is known about the use of a container.
type measured struct {
	whole bool // since it was started
	used  cloud.Usage
}

// measure reads the counters of a container until the context ends or the container does. Whatever fails here, the job does not notice.
func (d *Docker) measure(ctx context.Context, name string) {
	out, err := run(ctx, nil, "docker", "inspect", "--format", "{{.State.Pid}} {{.Id}}", name)
	pid, id, _ := strings.Cut(out, " ")
	if err != nil || pid == "0" {
		return
	}
	groups, err := os.ReadFile(filepath.Join("/proc", pid, "cgroup"))
	if err != nil {
		return
	}
	dir, err := groupOf(string(groups), id)
	if err != nil {
		return
	}
	tick := time.NewTicker(sampleEvery)
	defer tick.Stop()
	for {
		s, err := readGroup(dir)
		if err != nil {
			return
		}
		d.mu.Lock()
		if m := d.containers[name]; m != nil {
			m.used = add(m.used, s, m.whole)
		}
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// remember makes room for what a container uses, if there is none yet.
func (d *Docker) remember(name string, whole bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.containers == nil {
		d.containers = map[string]*measured{}
	}
	if d.containers[name] == nil {
		d.containers[name] = &measured{whole: whole}
	}
}

// Usage returns what a container has used until now, or until its end. Nothing is known before the first look at it.
func (d *Docker) Usage(name string) cloud.Usage {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m := d.containers[name]; m != nil {
		return m.used
	}
	return cloud.Usage{}
}
