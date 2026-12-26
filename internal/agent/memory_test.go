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

// The Docker of a job works with its data in memory, and does not take more than it may.
func TestVMDockerMemory(t *testing.T) {
	needVM(t)
	// The real job image, but the configuration of the runner is a shell script.
	const image = "runner-fleet-test-real-job"
	build := exec.CommandContext(t.Context(), "docker", "build", "--quiet", "--tag", image, "-")
	build.Stdin = strings.NewReader("FROM runner-fleet-job\n" + `ENTRYPOINT ["bash", "-c", "eval \"$ACTIONS_RUNNER_INPUT_JITCONFIG\""]`)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	d := &agent.Docker{Image: image, Runtime: "sysbox-runc", Network: "bridge"}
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
	places, _ := job("du -sm /var/lib/docker /var/lib/containerd; docker images; docker info; grep -m1 'path=\"/var' /var/log/dockerd.log")
	t.Log(places)
	fill := "docker run --rm docker.io/library/busybox:1.38 dd if=/dev/zero of=/file bs=1M count=1000"
	if out, err := job(fill); err == nil || !strings.Contains(out, "No space left on device") {
		t.Errorf("more than its part: %v: %s", err, out)
	}
	if out, err := job("docker run --rm docker.io/library/busybox:1.38 echo works"); err != nil || !strings.HasSuffix(out, "works") {
		t.Errorf("after a full disk: %v: %s", err, out)
	}
}
