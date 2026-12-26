package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"golang.org/x/oauth2"
)

func testTrial(t *testing.T) (*trial, *fakeGitHub, *fakeGoogle, *bytes.Buffer) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	github := newFakeGitHub(t)
	google := newFakeGoogle(t, github.url)
	tr, err := newTrial(settings{
		web: github.url, api: github.url + "/api/v3", repo: "example/app",
		auth: scaleset.GitHubAppAuth{ClientID: "client", InstallationID: 7, PrivateKey: string(block)},
		cloud: &compute{
			base: google.url, project: "my-ci-project", zone: "europe-west1-b",
			tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "google"}), http: http.DefaultClient,
		},
		subnet: "projects/my-ci-project/regions/europe-west1/subnetworks/ci",
		rounds: 3, scale: 0.01, perWindow: 1000, window: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	log := &bytes.Buffer{}
	tr.rec.out = log
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(log.String())
		}
	})
	return tr, github, google, log
}

func TestWholeTrial(t *testing.T) {
	tr, github, google, log := testTrial(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if err := tr.first(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tr.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"vm_start", "mailbox", "mailbox_sizes", "late_runner", "no_runner", "capacity", "lost_jobs", "vm_gone"} {
		if tr.rec.results[key] == nil {
			t.Errorf("no result %s", key)
		}
	}
	lost := tr.rec.results["lost_jobs"].(fields)
	for key, want := range map[string]string{
		"1_repeat_while_run_goes_on":    "already running",
		"2_repeat_first_after_the_run":  "accepted",
		"3_repeat_second_at_once":       "refused",
		"4_repeat_second_by_its_old_id": "current attempt",
		"5_repeat_second_by_its_new_id": "accepted",
		"real_failure_was_repeated":     "false",
	} {
		if !has(lost[key], want) {
			t.Errorf("%s = %v, want %q", key, lost[key], want)
		}
	}
	sizes := tr.rec.results["mailbox_sizes"].(fields)
	if has(sizes["orders_262144_bytes"], "refused") || !has(sizes["orders_262145_bytes"], "refused: ") {
		t.Errorf("sizes of orders: %v", sizes)
	}
	if sizes["report_262144_bytes"] != "arrived" || !has(sizes["report_262145_bytes"], "refused: 413") {
		t.Errorf("sizes of reports: %v", sizes)
	}
	if c := tr.rec.results["capacity"].(fields); c["assigned_without_room"] != false || c["assigned_after_room_s"] == nil {
		t.Errorf("capacity: %v", c)
	}
	if v := tr.rec.results["vm_gone"].(fields); v["conclusion"] != "failure" {
		t.Errorf("vm gone: %v", v)
	}
	if n := google.created; n != 1 {
		t.Errorf("%d VMs created, want 1", n)
	}
	if left := github.leftSets(); google.vm != nil || len(left) > 0 {
		t.Errorf("left behind: VM %v, scale sets %v", google.vm, left)
	}
	if strings.Contains(log.String(), "installation\"") || strings.Contains(log.String(), "PRIVATE KEY") {
		t.Error("a secret is in the log")
	}
}

func TestSecondRun(t *testing.T) {
	tr, github, google, _ := testTrial(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if err := errors.Join(tr.second(ctx), tr.cleanup(ctx)); err != nil {
		t.Fatal(err)
	}
	for way, conclusion := range map[string]string{"interrupted": "cancelled", "removed-by-client": "failure", "removed-by-rest": "failure"} {
		r, _ := tr.rec.results[way].(fields)
		if r["conclusion"] != conclusion || r["repeat"] != "accepted" || r["repeated_conclusion"] != "success" {
			t.Errorf("%s: %v", way, r)
		}
	}
	if s := tr.rec.results["mailbox_sizes"].(fields); s["report_262144_bytes"] != "arrived" {
		t.Errorf("sizes: %v", s)
	}
	if r := tr.rec.results["reports"].(spread); r.Count != 3 || r.Min < 0 || r.Max > 1 {
		t.Errorf("reports: %v", r)
	}
	if left := github.leftSets(); google.running() || google.created != 1 || len(left) > 0 {
		t.Errorf("VM left: %v, created: %d, scale sets left: %v", google.running(), google.created, left)
	}
}

func TestThirdRun(t *testing.T) {
	tr, github, google, _ := testTrial(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := errors.Join(tr.third(ctx), tr.cleanup(ctx)); err != nil {
		t.Fatal(err)
	}
	r, _ := tr.rec.results["interrupted"].(fields)
	if r["conclusion"] != "cancelled" || r["repeated_conclusion"] != "success" {
		t.Errorf("interrupted: %v", r)
	}
	if left := github.leftSets(); google.running() || google.created != 1 || len(left) > 0 {
		t.Errorf("VM left: %v, created: %d, scale sets left: %v", google.running(), google.created, left)
	}
}

func TestVMHasTheAgreedLimits(t *testing.T) {
	tr, _, google, _ := testTrial(t)
	google.noAgent = true
	items, err := tr.mail.items(orders{})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.cloud.create(t.Context(), tr.subnet, items); err != nil {
		t.Fatal(err)
	}
	s := google.body["scheduling"].(map[string]any)
	if !has(s["maxRunDuration"], "7200") || s["instanceTerminationAction"] != "DELETE" {
		t.Errorf("scheduling: %v", s)
	}
	if google.body["serviceAccounts"] != nil {
		t.Error("the VM has a service account")
	}
	if err := tr.cleanup(t.Context()); err != nil || google.vm != nil {
		t.Errorf("cleanup: %v, VM %v", err, google.vm)
	}
}

func TestPublicRepositoryIsRefused(t *testing.T) {
	tr, github, google, _ := testTrial(t)
	github.private = false
	if err := tr.first(t.Context()); err == nil || google.created != 0 {
		t.Errorf("err %v, %d VMs", err, google.created)
	}
}

func TestInterruptedTrialLeavesNothing(t *testing.T) {
	tr, github, google, _ := testTrial(t)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for !google.running() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
		cancel()
	}()
	if err := tr.first(ctx); err == nil {
		t.Error("an interrupted trial reports success")
	}
	if err := tr.cleanup(t.Context()); err != nil {
		t.Error(err)
	}
	if left := github.leftSets(); google.running() || len(left) > 0 {
		t.Errorf("left behind: VM %v, scale sets %v", google.running(), left)
	}
}

func (c *fakeGoogle) running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vm != nil
}
