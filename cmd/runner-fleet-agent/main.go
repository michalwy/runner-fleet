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
	"syscall"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
)

func main() {
	image := flag.String("image", "runner-fleet-job", "job `image`")
	runtime := flag.String("runtime", "sysbox-runc", "container `runtime` of the jobs")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mailbox := agent.NewGoogle(agent.GoogleMetadata, &http.Client{Transport: &http.Transport{}}) // never through a proxy
	docker := &agent.Docker{Image: *image, Runtime: *runtime, Network: "runner-fleet"}
	agent.New(mailbox, docker, func() { shutdown(log) }, log).Run(ctx)
}

// shutdown gives the runners some seconds to say goodbye.
func shutdown(log *slog.Logger) {
	time.Sleep(10 * time.Second)
	if err := exec.CommandContext(context.Background(), "systemctl", "poweroff").Run(); err != nil {
		log.Error("shutdown failed; the cloud deletes the VM at the end of its maximum run time", "error", err)
	}
}
