package agent_test

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
	"github.com/michalwy/runner-fleet/internal/cloud"
)

// The job image of these tests runs the configuration of the runner as a shell script.
const testImage = "runner-fleet-test-job"

func needDocker(t *testing.T) *agent.Docker {
	t.Helper()
	if os.Getenv("RUNNER_FLEET_TEST_DOCKER") == "" {
		t.Skip("set RUNNER_FLEET_TEST_DOCKER=1 to run containers")
	}
	build := exec.CommandContext(t.Context(), "docker", "build", "--quiet", "--tag", testImage, "testdata/job")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return &agent.Docker{Image: testImage, Runtime: "runc", Network: "bridge"}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestDockerContainer(t *testing.T) {
	d := needDocker(t)
	const name = "runner-fleet-test-life"
	script := `trap 'echo bye; exit 3' INT; echo "2026-12-01 12:00:00Z: Running job: test"; while :; do sleep 0.1; done`
	if err := d.Start(t.Context(), cloud.Runner{Name: name, Config: script}, cloud.JobLimits{Memory: 64 << 20}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), name) })
	if names, err := d.List(t.Context()); err != nil || !slices.Contains(names, name) {
		t.Errorf("not in the list: %v, %v", names, err)
	}
	limits := docker(t, "inspect", "--format", "{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.Privileged}}", name)
	if limits != "67108864 67108864 false" {
		t.Errorf("limits: %s", limits)
	}
	// Twice, as after a restart of the agent.
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		busy, ended := make(chan struct{}, 1), make(chan struct{})
		go func() { defer close(ended); _ = d.Watch(ctx, name, func() { busy <- struct{}{} }) }()
		select {
		case <-busy:
		case <-time.After(20 * time.Second):
			t.Fatal("the job was not noticed")
		}
		cancel()
		<-ended
	}
	ended := make(chan error, 1)
	go func() { ended <- d.Watch(t.Context(), name, func() {}) }()
	if err := d.Interrupt(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "exit code 3") {
			t.Errorf("ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still running after the interrupt")
	}
	for range 2 {
		if err := d.Remove(t.Context(), name); err != nil {
			t.Error(err)
		}
	}
	if names, _ := d.List(t.Context()); slices.Contains(names, name) {
		t.Error("still in the list")
	}
}
