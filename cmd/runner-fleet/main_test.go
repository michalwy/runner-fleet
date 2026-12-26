package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

const example = "../../config.example.yaml"

func TestCheck(t *testing.T) {
	var out strings.Builder
	if err := start([]string{"check", "-config", example}, &out); err != nil {
		t.Fatal(err)
	}
	if err := start([]string{"check", "-config", "main.go"}, &out); err == nil {
		t.Error("no error for a file that is no configuration")
	}
}

func TestSimulate(t *testing.T) {
	jobs := filepath.Join(t.TempDir(), "jobs.csv")
	if err := os.WriteFile(jobs, []byte("queued,seconds\n2026-12-01T12:00:00Z,600\n2026-12-01T12:00:00Z,600\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	args := []string{"simulate", "-config", example, "-jobs", jobs, "-slots", "1,2", "-idle-timeout", "2m,5m", "-price", "0.1"}
	if err := start(args, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("%d lines, want a header and four:\n%s", len(lines), out.String())
	}
	if one, two := strings.Fields(lines[1]), strings.Fields(lines[3]); one[4] != "2" || two[4] != "1" {
		t.Errorf("one slot must need two VMs, two slots one:\n%s", out.String())
	}
}

// TestServe checks that the configuration arrives where it should. The controller has its own tests.
func TestServe(t *testing.T) {
	c, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		at := places{github.Address{Web: w.URL, API: w.URL + "/api/v3"}, w.URL + "/compute/v1"}
		serve := func(ctx context.Context) error {
			return serve(ctx, c, pretend.AppKey(), at, w.Client, w.Tokens(), slog.New(slog.DiscardHandler))
		}
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
		defer stop()
		w.GitHub.Queue("test", "fleet", time.Minute)
		if err := serve(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("ended with %v", err)
		}
		if len(w.Google.All()) != 1 {
			t.Fatalf("%d VMs, want 1", len(w.Google.All()))
		}
		m := w.Google.All()[0]
		if m.Type != "n4d-standard-4" || m.Zone != "europe-west1-b" || !m.Spot || !strings.HasPrefix(m.Name, "example-") {
			t.Errorf("a wrong VM: %+v", m)
		}
		if limit := m.Body["scheduling"].(map[string]any)["maxRunDuration"].(map[string]any)["seconds"]; limit != "64800" {
			t.Errorf("Google deletes it after %v seconds, want 18 hours", limit)
		}
		m.Vanish()

		w.GitHub.Private = false
		if err := serve(t.Context()); !errors.Is(err, controller.ErrPublic) {
			t.Errorf("a public repository: %v", err)
		}
	})
}
