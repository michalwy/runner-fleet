package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
