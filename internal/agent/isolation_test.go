package agent_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
	"github.com/michalwy/runner-fleet/internal/cloud"
)

const (
	testPort = "18080"
	// serve answers every request with the word reached.
	serve = "mkdir /www; echo reached > /www/index.html; httpd -p " + testPort + " -h /www; "
)

// needVM skips a test outside of a VM of the fleet.
func needVM(t *testing.T) {
	t.Helper()
	if os.Getenv("RUNNER_FLEET_TEST_VM") == "" {
		t.Skip("only for a machine that is thrown away, after images/vm/install.sh: RUNNER_FLEET_TEST_VM=1")
	}
}

// Proves what a job cannot reach, with root in the job and with the network of the real agent. It needs root, changes the firewall and
// the routes of the machine and leaves the firewall behind, so it is for a machine that is thrown away afterwards: the one of CI, after
// images/vm/install.sh.
func TestVMIsolation(t *testing.T) {
	needVM(t)
	docker(t, "build", "--quiet", "--tag", testImage, "testdata/job")

	// The VM listens on all its addresses.
	vm := &http.Server{Addr: ":" + testPort, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, "reached")
	})}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", vm.Addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = vm.Serve(listener) }()
	t.Cleanup(func() { _ = vm.Close() })

	// One host outside of the VM, with an address in every network that is closed for jobs.
	private := []string{"169.254.77.2", "10.77.0.2", "172.30.77.2", "192.168.77.2", "100.77.0.2"}
	start(t, "outside", "--network", "none", testImage, serve+"sleep 900")
	pid := docker(t, "inspect", "--format", "{{.State.Pid}}", "outside")
	command(t, "ip", "link", "add", "rf-vm", "type", "veth", "peer", "name", "rf-outside", "netns", pid)
	command(t, "ip", "address", "add", "169.254.77.1/30", "dev", "rf-vm")
	command(t, "ip", "link", "set", "rf-vm", "up")
	inside := []string{"--target", pid, "--net", "ip"}
	command(t, "nsenter", append(inside, "link", "set", "rf-outside", "up")...)
	for i, a := range private {
		command(t, "nsenter", append(inside, "address", "add", a+[]string{"/30", "/32"}[min(i, 1)], "dev", "rf-outside")...)
		if i > 0 {
			command(t, "ip", "route", "add", a+"/32", "via", private[0])
		}
	}

	// Two jobs, started as the agent starts them. Twice prepared, as after a restart of the agent.
	d := &agent.Docker{Image: testImage, Runtime: "sysbox-runc", Network: "runner-fleet"}
	for range 2 {
		if err := d.Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"job", "neighbour"} {
		if err := d.Start(t.Context(), cloud.Runner{Name: name, Config: serve + "sleep 900"}, cloud.JobLimits{Memory: 256 << 20}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Remove(context.Background(), name) })
	}
	address := func(name string) string {
		return docker(t, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	}
	gateway := docker(t, "network", "inspect", "--format", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", "runner-fleet")
	neighbour := address("neighbour")

	// First that everything is there and that this way of asking finds it: a container beside the network of the jobs reaches it.
	start(t, "control", "--privileged", testImage, "sleep 900")
	control := append([]string{gateway}, private...)
	for _, a := range control {
		if !reaches(t, "control", a) {
			t.Errorf("the test is broken: a container without the firewall does not reach %s", a)
		}
	}
	command(t, "curl", "--silent", "--fail", "--max-time", "5", "http://"+net.JoinHostPort(neighbour, testPort)) // from the VM

	for _, a := range append(control, neighbour, "172.17.0.1", address("control"), "169.254.169.254") {
		if reaches(t, "job", a) {
			t.Errorf("the job reaches %s", a)
		}
	}
	// Whatever answers there, no port of the metadata server may be open.
	for _, port := range []string{"53", "80"} {
		if exec.CommandContext(t.Context(), "docker", "exec", "job", "nc", "-z", "-w", "3", "169.254.169.254", port).Run() == nil {
			t.Errorf("the job reaches port %s of the metadata server", port)
		}
	}
	for _, a := range addresses(t, "") {
		if a.To4() != nil && !a.IsLoopback() && reaches(t, "job", a.String()) {
			t.Errorf("the job reaches the VM at %s", a)
		}
	}

	// Root in the job can change its routes: the neighbour by way of the VM.
	docker(t, "exec", "job", "ip", "route", "add", neighbour+"/32", "via", gateway)
	if reaches(t, "job", neighbour) {
		t.Error("the job reaches its neighbour by way of the VM")
	}

	// It can also turn on IPv6, where the VM and the jobs have addresses without any configuration.
	for _, name := range []string{"control", "job", "neighbour"} {
		docker(t, "exec", name, "sysctl", "-w", "net.ipv6.conf.eth0.disable_ipv6=0")
	}
	time.Sleep(3 * time.Second) // new addresses are first checked for duplicates
	linkLocal := func(bridge string) string {
		for _, a := range addresses(t, bridge) {
			if a.IsLinkLocalUnicast() {
				return a.String() + "%eth0"
			}
		}
		t.Fatalf("the test is broken: %s has no IPv6 address", bridge)
		return ""
	}
	if !reaches(t, "control", linkLocal("docker0")) {
		t.Error("the test is broken: a container without the firewall does not reach the VM over IPv6")
	}
	if reaches(t, "job", linkLocal("runner-fleet0")) {
		t.Error("the job reaches the VM over IPv6")
	}
	neighbour6 := docker(t, "exec", "neighbour", "sh", "-c", "ip -6 address show dev eth0 | sed -n 's|.*inet6 \\(.*\\)/.*|\\1|p'")
	if !strings.HasPrefix(neighbour6, "fe80:") {
		t.Errorf("the test is broken: the neighbour has the IPv6 address %q", neighbour6)
	}
	if reaches(t, "job", neighbour6+"%eth0") {
		t.Error("the job reaches its neighbour over IPv6")
	}

	// The internet stays open, also when the name server of the VM is in a closed network, as it is on Google Cloud.
	resolvers, err := os.ReadFile("/run/systemd/resolve/resolv.conf")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(resolvers)) {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "nameserver" && net.ParseIP(f[1]).To4() != nil {
			rule := []string{"DOCKER-USER", "-i", "runner-fleet0", "-d", f[1], "-j", "REJECT"}
			command(t, "iptables", append([]string{"-w", "-I"}, rule...)...)
			t.Cleanup(func() {
				_ = exec.CommandContext(context.Background(), "iptables", append([]string{"-w", "-D"}, rule...)...).Run()
			})
		}
	}
	if out, err := exec.CommandContext(t.Context(), "docker", "exec", "job", "nc", "-z", "-w", "10", "github.com", "443").CombinedOutput(); err != nil {
		settings, _ := os.ReadFile("/etc/docker/daemon.json")
		t.Errorf("the job does not reach the internet: %v: %s\n%s\n%s", err, out, docker(t, "exec", "job", "cat", "/etc/resolv.conf"), settings)
	}
}

// start runs a container that is not a job; the last argument is its script.
func start(t *testing.T, name string, args ...string) {
	t.Helper()
	script := args[len(args)-1]
	args = append([]string{"run", "--detach", "--name", name, "--env", "ACTIONS_RUNNER_INPUT_JITCONFIG=" + script}, args[:len(args)-1]...)
	docker(t, args...)
	t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "rm", "--force", name).Run() })
}

func command(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v: %s", name, strings.Join(args, " "), err, out)
	}
}

// reaches tells if a container gets an answer from an address.
func reaches(t *testing.T, container, address string) bool {
	t.Helper()
	ask := fmt.Sprintf(`printf 'GET / HTTP/1.0\r\n\r\n' | nc -w 3 %s %s`, address, testPort)
	out, _ := exec.CommandContext(t.Context(), "docker", "exec", container, "sh", "-c", ask).CombinedOutput()
	return strings.Contains(string(out), "reached")
}

// addresses are those of one interface of the VM, or of all.
func addresses(t *testing.T, name string) []net.IP {
	t.Helper()
	list, err := net.InterfaceAddrs()
	if name != "" {
		var i *net.Interface
		if i, err = net.InterfaceByName(name); err == nil {
			list, err = i.Addrs()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	var ips []net.IP
	for _, a := range list {
		if n, ok := a.(*net.IPNet); ok {
			ips = append(ips, n.IP)
		}
	}
	return ips
}
