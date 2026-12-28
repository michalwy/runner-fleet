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
	"sync"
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

	mu         sync.Mutex
	containers map[string]*measured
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
	for _, chain := range []string{"RUNNER-FLEET", "RUNNER-FLEET-HOST"} {
		if _, err := run(ctx, nil, "iptables", "-w", "-n", "-L", chain); err != nil {
			if _, err := run(ctx, nil, "iptables", "-w", "-N", chain); err != nil {
				return err
			}
		}
	}
	for _, to := range blocked {
		if err := rule(ctx, "iptables", "-A", "RUNNER-FLEET", "-d", to, "-j", "REJECT"); err != nil {
			return err
		}
	}
	return errors.Join(
		rule(ctx, "iptables", "-A", "RUNNER-FLEET-HOST", "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "RETURN"),
		rule(ctx, "iptables", "-A", "RUNNER-FLEET-HOST", "-j", "REJECT"),
		rule(ctx, "iptables", "-I", "DOCKER-USER", "-i", bridge, "-j", "RUNNER-FLEET"),
		rule(ctx, "iptables", "-I", "INPUT", "-i", bridge, "-j", "RUNNER-FLEET-HOST"),
		// The network has no IPv6, but root in a job can turn it on, and then the bridge answers at its link-local address.
		rule(ctx, "ip6tables", "-I", "INPUT", "-i", bridge, "-j", "DROP"),
		rule(ctx, "ip6tables", "-I", "FORWARD", "-i", bridge, "-j", "DROP"),
	)
}

// rule adds a rule to the firewall (-A at the end of its chain, -I at the start), if it is not there yet.
func rule(ctx context.Context, command, how string, rule ...string) error {
	if _, err := run(ctx, nil, command, append([]string{"-w", "-C"}, rule...)...); err == nil {
		return nil
	}
	_, err := run(ctx, nil, command, append([]string{"-w", how}, rule...)...)
	return err
}

// List names the containers of runners.
func (d *Docker) List(ctx context.Context) ([]string, error) {
	out, err := run(ctx, nil, "docker", "ps", "--all", "--filter", "label="+runnerLabel, "--format", "{{.Names}}")
	return strings.Fields(out), err
}

// Start runs the job image with the configuration of one runner.
func (d *Docker) Start(ctx context.Context, r cloud.Runner, limits cloud.JobLimits) error {
	memory := strconv.FormatInt(limits.Memory, 10)
	// The configuration is a secret. In the environment of the docker command no other user of the VM can see it.
	args := []string{"run", "--detach",
		"--name", r.Name, "--hostname", r.Name, "--label", runnerLabel, "--runtime", d.Runtime, "--network", d.Network,
		"--memory", memory, "--memory-swap", memory, "--log-opt", "max-size=10m",
		"--env", "ACTIONS_RUNNER_INPUT_JITCONFIG"}
	if limits.DockerMemory > 0 {
		// What is written there counts for the memory of the container. By default Docker lets nothing run from such a place.
		args = append(args, "--tmpfs", "/var/lib/docker:exec,suid,dev,mode=710,size="+strconv.FormatInt(limits.DockerMemory, 10))
	}
	d.remember(r.Name, true)
	_, err := run(ctx, []string{"ACTIONS_RUNNER_INPUT_JITCONFIG=" + r.Config}, "docker", append(args, d.Image)...)
	return err
}

// Watch reads the output of the runner from its beginning until it ends.
func (d *Docker) Watch(ctx context.Context, name string, busy func()) error {
	// A container that never started, because the agent ended in between, would block here for ever.
	if state, err := run(ctx, nil, "docker", "inspect", "--format", "{{.State.Status}}", name); err != nil || state == "created" {
		return errors.Join(err, errors.New("the container never started"))
	}
	d.remember(name, false) // it is there already, or an earlier agent started it
	measuring, stop := context.WithCancel(ctx)
	defer stop()
	go d.measure(measuring, name)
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
	if err == nil {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.containers, name)
	}
	return err
}
