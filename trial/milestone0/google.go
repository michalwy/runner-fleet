package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"time"

	"golang.org/x/oauth2"
)

// compute is the part of the Compute Engine API that the trial needs.
type compute struct {
	base    string // https://compute.googleapis.com/compute/v1
	project string
	zone    string
	tokens  oauth2.TokenSource
	http    *http.Client
}

const (
	vmLabel      = "runner-fleet-trial"
	vmName       = "runner-fleet-trial"
	maxVMSeconds = 2 * 60 * 60 // after this Google deletes the VM, whatever happened to us
)

func (c *compute) call(ctx context.Context, method, p string, body, reply any) error {
	t, err := c.tokens.Token()
	if err != nil {
		return fmt.Errorf("google token: %w", err)
	}
	u := fmt.Sprintf("%s/projects/%s/zones/%s%s", c.base, c.project, c.zone, p)
	return sendJSON(ctx, c.http, method, u, t.AccessToken, nil, body, reply)
}

type operation struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Error  *struct {
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	} `json:"error"`
}

// do starts an operation and waits until it is done.
func (c *compute) do(ctx context.Context, method, p string, body any) error {
	var op operation
	if err := c.call(ctx, method, p, body, &op); err != nil {
		return err
	}
	for op.Status != "DONE" {
		if err := sleep(ctx, 300*time.Millisecond); err != nil {
			return err
		}
		if err := c.call(ctx, http.MethodGet, "/operations/"+op.Name, nil, &op); err != nil {
			return err
		}
	}
	if op.Error != nil && len(op.Error.Errors) > 0 {
		e := op.Error.Errors[0]
		return fmt.Errorf("%s: %s", e.Code, e.Message)
	}
	return nil
}

type metadataItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type metadata struct {
	Fingerprint string         `json:"fingerprint,omitempty"`
	Items       []metadataItem `json:"items"`
}

type instance struct {
	Name     string            `json:"name"`
	Status   string            `json:"status"`
	Labels   map[string]string `json:"labels"`
	Metadata metadata          `json:"metadata"`
}

// create makes the VM of the trial: no service account, no inbound connection, deleted by Google after two hours.
func (c *compute) create(ctx context.Context, subnet string, items []metadataItem) error {
	return c.do(ctx, http.MethodPost, "/instances", map[string]any{
		"name":        vmName,
		"machineType": fmt.Sprintf("zones/%s/machineTypes/e2-medium", c.zone),
		"labels":      map[string]string{vmLabel: "true"},
		"metadata":    metadata{Items: items},
		"disks": []any{map[string]any{
			"boot":       true,
			"autoDelete": true,
			"initializeParams": map[string]any{
				"sourceImage": "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64",
				"diskSizeGb":  "20",
				"diskType":    fmt.Sprintf("zones/%s/diskTypes/pd-balanced", c.zone),
			},
		}},
		"networkInterfaces": []any{map[string]any{
			"subnetwork":    subnet,
			"accessConfigs": []any{map[string]any{"type": "ONE_TO_ONE_NAT", "name": "External NAT"}},
		}},
		"scheduling": map[string]any{
			"maxRunDuration":            map[string]any{"seconds": fmt.Sprint(maxVMSeconds)},
			"instanceTerminationAction": "DELETE",
			"automaticRestart":          false,
		},
	})
}

func (c *compute) get(ctx context.Context) (instance, error) {
	var i instance
	return i, wrap("instance", c.call(ctx, http.MethodGet, "/instances/"+vmName, nil, &i))
}

func (c *compute) delete(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/instances/"+name, nil)
}

// leftovers lists the VMs and the disks of the trial that exist now.
func (c *compute) leftovers(ctx context.Context) (vms, disks []string, err error) {
	for _, kind := range []struct {
		path, filter string
		into         *[]string
	}{
		{"/instances", "labels." + vmLabel + "=true", &vms},
		{"/disks", "name=" + vmName, &disks}, // a boot disk has the name of its VM
	} {
		var reply struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		q := kind.path + "?filter=" + url.QueryEscape(kind.filter)
		if err := c.call(ctx, http.MethodGet, q, nil, &reply); err != nil {
			return nil, nil, fmt.Errorf("list %s: %w", path.Base(kind.path), err)
		}
		for _, i := range reply.Items {
			*kind.into = append(*kind.into, i.Name)
		}
	}
	return vms, disks, nil
}

// setMetadata replaces all metadata of the VM: the API knows no change of a single key.
func (c *compute) setMetadata(ctx context.Context, m metadata) error {
	return c.do(ctx, http.MethodPost, "/instances/"+vmName+"/setMetadata", m)
}

// report reads the agent's report. It returns nil while there is none.
func (c *compute) report(ctx context.Context) (*report, error) {
	var reply struct {
		QueryValue struct {
			Items []struct {
				Value string `json:"value"`
			} `json:"items"`
		} `json:"queryValue"`
	}
	err := c.call(ctx, http.MethodGet, "/instances/"+vmName+"/getGuestAttributes?queryPath=trial/report", nil, &reply)
	var api *apiError
	if errors.As(err, &api) && api.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil || len(reply.QueryValue.Items) == 0 {
		return nil, err
	}
	var r report
	return &r, json.Unmarshal([]byte(reply.QueryValue.Items[0].Value), &r)
}

func (c *compute) serialOutput(ctx context.Context) (string, error) {
	var reply struct {
		Contents string `json:"contents"`
	}
	err := c.call(ctx, http.MethodGet, "/instances/"+vmName+"/serialPort?port=1", nil, &reply)
	return reply.Contents, err
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
