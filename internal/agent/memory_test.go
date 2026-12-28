package agent_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
	"github.com/michalwy/runner-fleet/internal/cloud"
)

// realImage is the job image, but the configuration of the runner is a shell script.
func realImage(t *testing.T) string {
	t.Helper()
	const image = "runner-fleet-test-real-job"
	build := exec.CommandContext(t.Context(), "docker", "build", "--quiet", "--tag", image, "-")
	build.Stdin = strings.NewReader("FROM runner-fleet-job\n" + `ENTRYPOINT ["bash", "-c", "eval \"$ACTIONS_RUNNER_INPUT_JITCONFIG\""]`)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return image
}

// The Docker of a job works with its data in memory, and does not take more than it may.
func TestVMDockerMemory(t *testing.T) {
	needVM(t)
	d := &agent.Docker{Image: realImage(t), Runtime: "sysbox-runc", Network: "bridge"}
	const name = "memory"
	runner := cloud.Runner{Name: name, Config: "dockerd > /var/log/dockerd.log 2>&1 & exec sleep 900"}
	if err := d.Start(t.Context(), runner, cloud.JobLimits{Memory: 2 << 30, DockerMemory: 512 << 20}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), name) })
	job := func(script string) (string, error) {
		out, err := exec.CommandContext(t.Context(), "docker", "exec", name, "bash", "-c", script).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	for start := time.Now(); ; time.Sleep(time.Second) {
		if _, err := job("docker info"); err == nil {
			break
		} else if time.Since(start) > time.Minute {
			log, _ := job("tail -n 40 /var/log/dockerd.log")
			t.Fatalf("the Docker of the job does not start: %s", log)
		}
	}
	if out, err := job("docker run --rm docker.io/library/busybox:1.38 echo works"); err != nil || !strings.HasSuffix(out, "works") {
		t.Fatalf("a container in the job: %v: %s", err, out)
	}
	if out, _ := job("docker info --format '{{.Driver}}'"); !strings.HasPrefix(out, "overlay") {
		t.Errorf("storage driver %s, which is slow and large", out)
	}
	if out, _ := job("stat --file-system --format %T /var/lib/docker; df --output=size -BM /var/lib/docker | tail -n 1"); strings.Join(strings.Fields(out), " ") != "tmpfs 512M" {
		t.Errorf("the data of Docker is in %s", out)
	}
	fill := "docker run --rm docker.io/library/busybox:1.38 dd if=/dev/zero of=/file bs=1M count=1000"
	if out, err := job(fill); err == nil || !strings.Contains(out, "No space left on device") {
		t.Errorf("more than its part: %v: %s", err, out)
	}
	if out, err := job("docker run --rm docker.io/library/busybox:1.38 echo works"); err != nil || !strings.HasSuffix(out, "works") {
		t.Errorf("after a full disk: %v: %s", err, out)
	}
}

// What a job uses is known until its end and after it, with what runs in the Docker of the job.
func TestVMUsage(t *testing.T) {
	needVM(t)
	d := &agent.Docker{Image: realImage(t), Runtime: "sysbox-runc", Network: "bridge"}
	const name = "usage"
	// 400 MB of Docker's data in memory, 300 MB of a process, 200 MB on the disk of the VM, and 5 seconds of one processor.
	const script = `dockerd > /var/log/dockerd.log 2>&1 & until docker info > /dev/null 2>&1; do sleep 0.5; done
docker run --rm docker.io/library/busybox:1.38 sh -c 'dd if=/dev/zero of=/file bs=1M count=400; timeout 5 sh -c "while :; do :; done"; sleep 4'
dd if=/dev/zero of=/home/file bs=1M count=200 conv=fsync
head -c 300M /dev/zero | tail -c 300M | { sleep 5; cat > /dev/null; }
sleep 3; exit 7`
	if err := d.Start(t.Context(), cloud.Runner{Name: name, Config: script}, cloud.JobLimits{Memory: 2 << 30, DockerMemory: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), name) })
	if err := d.Watch(t.Context(), name, func() {}); err == nil || !strings.Contains(err.Error(), "exit code 7") {
		t.Fatalf("ended with %v", err)
	}
	u := d.Usage(name)
	t.Logf("%+v", u)
	const mb = 1 << 20
	for what, ok := range map[string]bool{
		"CPU": u.CPU >= 5 && u.CPU < 60, "waiting for a processor": u.CPUWait > 0 && u.CPUWait < 60, "files in memory": u.Files >= 400*mb && u.Files < 700*mb,
		"processes": u.Processes >= 300*mb && u.Processes < 900*mb, "memory": u.Memory >= max(u.Files, u.Processes) && u.Memory <= u.Files+u.Processes,
		"memory with cache": u.WithCache >= u.Memory*9/10 && u.WithCache <= 2<<30, "written": u.Written >= 190*mb && u.Written < 1000*mb,
	} {
		if !ok {
			t.Errorf("wrong: %s", what)
		}
	}
	if err := d.Remove(t.Context(), name); err != nil || d.Usage(name) != (cloud.Usage{}) {
		t.Errorf("after its removal: %+v, %v", d.Usage(name), err)
	}
}
