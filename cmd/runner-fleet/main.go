// Command runner-fleet is the controller of a fleet of self-hosted GitHub Actions runners.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/michalwy/runner-fleet/internal/config"
)

const usage = `usage: runner-fleet <command> [options]

commands:
  run       run the fleet until SIGTERM; start it again when it ends with an error;
            with -dry-run follow the real jobs, but create and change nothing
  check     read the configuration file and say what is wrong with it
  guard     look once for VMs and disks at Verda that nobody ends, and delete them; run it every
            10 minutes, away from the controller
  simulate  replay a list of jobs with pretended VMs and print cost and waiting time
`

func main() {
	if err := start(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "runner-fleet:", err)
		os.Exit(1)
	}
}

func start(args []string, out io.Writer) error {
	command := ""
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch command {
	case "run":
		return runController(args, out)
	case "check":
		return check(args, out)
	case "guard":
		return runGuard(args, out)
	case "simulate":
		return runSimulate(args, out)
	default:
		return fmt.Errorf("unknown command %q\n%s", command, usage)
	}
}

func check(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	path := flags.String("config", "runner-fleet.yaml", "configuration `file`")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if _, err := config.Load(*path); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "%s is fine\n", *path)
	return err
}
