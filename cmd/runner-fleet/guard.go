package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud/verda"
	"github.com/michalwy/runner-fleet/internal/config"
)

// guardTime is how long one look may take.
const guardTime = 5 * time.Minute

// runGuard looks once at the clouds that do not end a VM by themselves. Only Verda is one.
func runGuard(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("guard", flag.ContinueOnError)
	path := flags.String("config", "runner-fleet.yaml", "configuration `file`, the same as for run")
	if err := flags.Parse(args); err != nil {
		return err
	}
	c, err := config.Load(*path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return guard(ctx, c, outside{client: &http.Client{}, verda: verda.API}, slog.New(slog.NewJSONHandler(out, nil)))
}

func guard(ctx context.Context, c *config.Config, to outside, log *slog.Logger) error {
	if c.Provider.Verda == nil {
		return errors.New("there is nothing to guard without provider.verda: the other clouds end each VM by themselves")
	}
	ctx, cancel := context.WithTimeout(ctx, guardTime)
	defer cancel()
	return to.verdaOf(c, log).Guard(ctx)
}
