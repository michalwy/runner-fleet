// Command runner-fleet-agent runs on every VM of a fleet. See internal/agent.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
)

func main() {
	image := flag.String("image", "runner-fleet-job", "job `image`")
	runtime := flag.String("runtime", "sysbox-runc", "container `runtime` of the jobs")
	ahead := flag.Bool("read-ahead", false, "only read the files that the first jobs need, then end")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if *ahead {
		agent.ReadAhead(log)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mailbox, err := open(ctx, log)
	if err != nil {
		log.Error("no mailbox", "error", err) // or somebody stops the agent
		return
	}
	docker := &agent.Docker{Image: *image, Runtime: *runtime, Network: "runner-fleet"}
	agent.New(mailbox, docker, func() { shutdown(log) }, log).Run(ctx)
}

// open finds the mailbox of the cloud that this VM is in. The firmware names the maker of the VM.
func open(ctx context.Context, log *slog.Logger) (agent.Mailbox, error) {
	client := &http.Client{Transport: &http.Transport{}} // never through a proxy
	if links, err := os.ReadFile(agent.LinksFile); err == nil {
		client.Timeout = time.Minute
		return agent.NewLinks(links, client)
	}
	maker, err := os.ReadFile("/sys/class/dmi/id/sys_vendor")
	if err != nil {
		log.Warn("it is not known which cloud this is, so it must be Google", "error", err)
	}
	if strings.TrimSpace(string(maker)) != "Amazon EC2" {
		return agent.NewGoogle(agent.GoogleMetadata, client), nil
	}
	client.Timeout = time.Minute
	mailbox := agent.NewAWS(client, nil)
	return mailbox, agent.Retry(ctx, log, "mailbox", func() error { return mailbox.Open(ctx) })
}

// shutdown gives the runners some seconds to say goodbye.
func shutdown(log *slog.Logger) {
	time.Sleep(10 * time.Second)
	if err := exec.CommandContext(context.Background(), "systemctl", "poweroff").Run(); err != nil {
		log.Error("shutdown failed; the cloud deletes the VM at the end of its maximum run time", "error", err)
	}
}
