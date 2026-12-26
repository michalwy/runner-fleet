package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

const (
	bridge      = "runner-fleet0"
	runnerLabel = "runner-fleet.runner"
	// gotJob is what the runner prints when its job starts.
	gotJob = ": Running job: "
)

// blocked are the networks that a job must not reach: the metadata server with the configurations of the other jobs, and
// everything private.
var blocked = []string{"169.254.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10"}

// Docker is a Runtime that uses the docker command.
type Docker struct {
	Image   string
	Runtime string // sysbox-runc, so that root in the job is nobody on the VM
	Network string // of the runners; Prepare creates it
}

func run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("%s %s: %w: %s", name, args[0], err, strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

// Prepare creates the network of the runners and closes everything that is not the internet.
func (d *Docker) Prepare(ctx context.Context) error {
	if _, err := run(ctx, nil, "docker", "network", "inspect", d.Network); err != nil {
		// Without inter-container communication one job cannot reach the other.
		_, err := run(ctx, nil, "docker", "network", "create",
			"--opt", "com.docker.network.bridge.name="+bridge, "--opt", "com.docker.network.bridge.enable_icc=false", d.Network)
		if err != nil {
			return err
		}
	}
	// Two chains of our own: what passes through the VM, and what is for the VM itself.
	rules := [][]string{}
	for _, to := range blocked {
		rules = append(rules, []string{"RUNNER-FLEET", "-d", to, "-j", "REJECT"})
	}
	rules = append(rules, []string{"RUNNER-FLEET-HOST", "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "RETURN"},
		[]string{"RUNNER-FLEET-HOST", "-j", "REJECT"})
	for _, chain := range []string{"RUNNER-FLEET", "RUNNER-FLEET-HOST"} {
		if _, err := iptables(ctx, "-n", "-L", chain); err != nil {
			if _, err := iptables(ctx, "-N", chain); err != nil {
				return err
			}
		}
	}
	for _, r := range rules {
		if _, err := iptables(ctx, append([]string{"-C"}, r...)...); err != nil {
			if _, err := iptables(ctx, append([]string{"-A"}, r...)...); err != nil {
				return err
			}
		}
	}
	for from, to := range map[string]string{"DOCKER-USER": "RUNNER-FLEET", "INPUT": "RUNNER-FLEET-HOST"} {
		jump := []string{from, "-i", bridge, "-j", to}
		if _, err := iptables(ctx, append([]string{"-C"}, jump...)...); err != nil {
			if _, err := iptables(ctx, append([]string{"-I"}, jump...)...); err != nil {
				return err
			}
		}
	}
	return nil
}

func iptables(ctx context.Context, args ...string) (string, error) {
	return run(ctx, nil, "iptables", append([]string{"-w"}, args...)...)
}

// List names the containers of runners.
func (d *Docker) List(ctx context.Context) ([]string, error) {
	out, err := run(ctx, nil, "docker", "ps", "--all", "--filter", "label="+runnerLabel, "--format", "{{.Names}}")
	return strings.Fields(out), err
}

// Start runs the job image with the configuration of one runner.
func (d *Docker) Start(ctx context.Context, r cloud.Runner, memory int64) error {
	limit := strconv.FormatInt(memory, 10)
	// The configuration is a secret. In the environment of the docker command no other user of the VM can see it.
	_, err := run(ctx, []string{"ACTIONS_RUNNER_INPUT_JITCONFIG=" + r.Config}, "docker", "run", "--detach",
		"--name", r.Name, "--hostname", r.Name, "--label", runnerLabel, "--runtime", d.Runtime, "--network", d.Network,
		"--memory", limit, "--memory-swap", limit, "--log-opt", "max-size=10m",
		"--env", "ACTIONS_RUNNER_INPUT_JITCONFIG", d.Image)
	return err
}

// Watch reads the output of the runner from its beginning until it ends.
func (d *Docker) Watch(ctx context.Context, name string, busy func()) error {
	// A container that never started, because the agent ended in between, would block here for ever.
	if state, err := run(ctx, nil, "docker", "inspect", "--format", "{{.State.Status}}", name); err != nil || state == "created" {
		return errors.Join(err, errors.New("the container never started"))
	}
	for {
		cmd := exec.CommandContext(ctx, "docker", "logs", "--follow", name)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		lines := bufio.NewReader(out)
		for {
			line, err := lines.ReadString('\n')
			if strings.Contains(line, gotJob) {
				busy()
			}
			if err != nil {
				break
			}
		}
		_ = cmd.Wait()
		// The output can end early, for example when Docker itself restarts.
		state, err := run(ctx, nil, "docker", "inspect", "--format", "{{.State.Status}} with exit code {{.State.ExitCode}}", name)
		if err != nil || !strings.HasPrefix(state, "running") {
			return errors.Join(err, errors.New(state))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Interrupt sends SIGINT, which the runner answers by ending its job and telling GitHub.
func (d *Docker) Interrupt(ctx context.Context, name string) error {
	_, err := run(ctx, nil, "docker", "kill", "--signal", "INT", name)
	return err
}

// Remove deletes the container with its volumes, running or not. No error if there is none.
func (d *Docker) Remove(ctx context.Context, name string) error {
	_, err := run(ctx, nil, "docker", "rm", "--force", "--volumes", name)
	return err
}
