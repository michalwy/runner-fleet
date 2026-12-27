// Package google creates VMs at Google Compute Engine. It talks to the REST API directly, because it needs only a few calls of it.
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

const (
	labelFleet   = "runner-fleet"
	labelProfile = "runner-fleet-profile"
	labelVariant = "runner-fleet-variant"

	// OrdersKey is the key of the VM's metadata where the agent finds its orders.
	OrdersKey = "runner-fleet-orders"
	// ReportPath is the guest attribute where the agent leaves its report.
	ReportPath = "runner-fleet/report"

	// Scope is what the controller needs to do.
	Scope = "https://www.googleapis.com/auth/compute"
)

// Settings say where the VMs are created.
type Settings struct {
	Fleet   string
	Project string
	Subnet  string
	Image   string
	DiskGB  int
	Zones   []string // where the fleet creates VMs
}

// Google is a cloud.Provider.
type Google struct {
	settings Settings
	base     string
	http     *http.Client
	tokens   oauth2.TokenSource
}

var (
	_ cloud.Provider  = (*Google)(nil)
	_ cloud.Pricer    = (*Google)(nil)
	_ cloud.Historian = (*Google)(nil)
)

// New returns the provider. The base is https://compute.googleapis.com/compute/v1, except in tests.
func New(s Settings, base string, client *http.Client, tokens oauth2.TokenSource) *Google {
	return &Google{settings: s, base: base, http: client, tokens: tokens}
}

type apiError struct {
	Status  int
	Reason  string
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Message) }

func isStatus(err error, status int) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == status
}

// call sends one request below projects/{project}.
func (g *Google) call(ctx context.Context, method, path string, body, reply any) error {
	return g.callAt(ctx, g.base, method, path, body, reply)
}

func (g *Google) callAt(ctx context.Context, base, method, path string, body, reply any) error {
	token, err := g.tokens.Token()
	if err != nil {
		return fmt.Errorf("access token: %w", err)
	}
	var content io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/projects/"+g.settings.Project+path, content)
	if err != nil {
		return err
	}
	token.SetAuthHeader(req)
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return readError(resp.StatusCode, b)
	}
	return json.Unmarshal(b, reply)
}

func readError(status int, b []byte) *apiError {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) != nil || e.Error.Message == "" {
		return &apiError{Status: status, Message: strings.TrimSpace(string(b[:min(len(b), 300)]))}
	}
	reason := ""
	if len(e.Error.Errors) > 0 {
		reason = e.Error.Errors[0].Reason
	}
	return &apiError{status, reason, e.Error.Message}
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

// finish waits until an operation is done.
func (g *Google) finish(ctx context.Context, zone string, op operation) error {
	for op.Status != "DONE" {
		// Google answers when it is done, and after two minutes at the latest.
		if err := g.call(ctx, http.MethodPost, "/zones/"+zone+"/operations/"+op.Name+"/wait", nil, &op); err != nil {
			return err
		}
	}
	if op.Error == nil || len(op.Error.Errors) == 0 {
		return nil
	}
	e := op.Error.Errors[0]
	err := fmt.Errorf("%s: %s", e.Code, e.Message)
	if strings.Contains(e.Code, "RESOURCE_POOL_EXHAUSTED") || strings.Contains(e.Code, "QUOTA_EXCEEDED") {
		return fmt.Errorf("%w: %w", cloud.ErrNoCapacity, err)
	}
	return err
}

type metadataItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type metadata struct {
	Fingerprint string         `json:"fingerprint,omitempty"`
	Items       []metadataItem `json:"items"`
}

type scheduling struct {
	ProvisioningModel string `json:"provisioningModel"`
}

type instance struct {
	Name              string            `json:"name"`
	Zone              string            `json:"zone"`        // a URL
	MachineType       string            `json:"machineType"` // a URL
	Scheduling        scheduling        `json:"scheduling"`
	Status            string            `json:"status"`
	CreationTimestamp time.Time         `json:"creationTimestamp"`
	Labels            map[string]string `json:"labels"`
	Metadata          metadata          `json:"metadata"`
}

func (i instance) orders() (cloud.Orders, error) {
	var o cloud.Orders
	at := slices.IndexFunc(i.Metadata.Items, func(m metadataItem) bool { return m.Key == OrdersKey })
	if at < 0 {
		return o, nil
	}
	return o, json.Unmarshal([]byte(i.Metadata.Items[at].Value), &o)
}

// Create makes a VM without a service account, which Google deletes by itself after the maximum run time.
func (g *Google) Create(ctx context.Context, spec cloud.Spec) error {
	orders, err := json.Marshal(spec.Orders)
	if err != nil {
		return err
	}
	m := spec.Machine
	region := m.Zone[:strings.LastIndex(m.Zone, "-")]
	model := "STANDARD"
	if m.Spot {
		model = "SPOT"
	}
	labels := map[string]string{labelFleet: g.settings.Fleet, labelProfile: spec.Profile}
	if spec.Variant != "" {
		labels[labelVariant] = spec.Variant
	}
	body := map[string]any{
		"name":        spec.Name,
		"machineType": fmt.Sprintf("zones/%s/machineTypes/%s", m.Zone, m.Type),
		"labels":      labels,
		"metadata": metadata{Items: []metadataItem{
			{"enable-guest-attributes", "TRUE"},
			{"block-project-ssh-keys", "TRUE"},
			{OrdersKey, string(orders)},
		}},
		"disks": []any{map[string]any{
			"boot":       true,
			"autoDelete": true,
			"initializeParams": map[string]any{
				"sourceImage": g.settings.Image,
				"diskSizeGb":  fmt.Sprint(g.settings.DiskGB),
				"diskType":    fmt.Sprintf("zones/%s/diskTypes/%s", m.Zone, m.DiskType),
				"labels":      labels,
			},
		}},
		"networkInterfaces": []any{map[string]any{
			"subnetwork":    fmt.Sprintf("projects/%s/regions/%s/subnetworks/%s", g.settings.Project, region, g.settings.Subnet),
			"accessConfigs": []any{map[string]any{"type": "ONE_TO_ONE_NAT", "name": "External NAT"}},
		}},
		"scheduling": map[string]any{
			"provisioningModel":         model,
			"maxRunDuration":            map[string]any{"seconds": fmt.Sprint(int64(spec.MaxRunTime.Seconds()))},
			"instanceTerminationAction": "DELETE",
			"automaticRestart":          false,
		},
	}
	if _, err := g.tokens.Token(); err != nil {
		return fmt.Errorf("create %s: %w: access token: %w", spec.Name, cloud.ErrNotCreated, err)
	}
	var op operation
	if err := g.call(ctx, http.MethodPost, "/zones/"+m.Zone+"/instances", body, &op); err != nil {
		var e *apiError
		if errors.As(err, &e) && (e.Reason == "quotaExceeded" || strings.Contains(e.Message, "RESOURCE_POOL_EXHAUSTED")) {
			err = fmt.Errorf("%w: %w", cloud.ErrNoCapacity, err)
		}
		return fmt.Errorf("create %s: %w", spec.Name, err)
	}
	if err := g.finish(ctx, m.Zone, op); err != nil {
		return fmt.Errorf("create %s: %w", spec.Name, err)
	}
	return nil
}

func instancePath(vm cloud.Ref) string { return "/zones/" + vm.Zone + "/instances/" + vm.Name }

// Delete starts the deletion of a VM.
func (g *Google) Delete(ctx context.Context, vm cloud.Ref) error {
	err := g.call(ctx, http.MethodDelete, instancePath(vm), nil, &operation{})
	if err != nil && !isStatus(err, http.StatusNotFound) {
		return fmt.Errorf("delete %s: %w", vm, err)
	}
	return nil
}

// List asks for the VMs of all zones, because an older configuration may have had other ones.
func (g *Google) List(ctx context.Context) ([]cloud.VM, error) {
	q := url.Values{
		"filter": {fmt.Sprintf("labels.%s=%s", labelFleet, g.settings.Fleet)},
		// Without it, trouble in any zone of the world would hide everything. The zones of the fleet are checked below.
		"returnPartialSuccess": {"true"},
	}
	var vms []cloud.VM
	for {
		var reply struct {
			Items map[string]struct {
				Instances []instance `json:"instances"`
				Warning   struct {
					Code string `json:"code"`
				} `json:"warning"`
			} `json:"items"`
			Unreachables  []string `json:"unreachables"`
			NextPageToken string   `json:"nextPageToken"`
		}
		if err := g.call(ctx, http.MethodGet, "/aggregated/instances?"+q.Encode(), nil, &reply); err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		for _, scope := range slices.Sorted(maps.Keys(reply.Items)) {
			part := reply.Items[scope]
			if part.Warning.Code == "UNREACHABLE" {
				reply.Unreachables = append(reply.Unreachables, scope)
			}
			for _, i := range part.Instances {
				vm, err := toVM(i)
				if err != nil {
					return nil, fmt.Errorf("list: %w", err)
				}
				vms = append(vms, vm)
			}
		}
		for _, u := range reply.Unreachables {
			if zone := path.Base(u); slices.Contains(g.settings.Zones, zone) {
				return nil, fmt.Errorf("list: zone %s does not answer", zone)
			}
		}
		if reply.NextPageToken == "" {
			return vms, nil
		}
		q.Set("pageToken", reply.NextPageToken)
	}
}

func toVM(i instance) (cloud.VM, error) {
	vm := cloud.VM{
		Ref:     cloud.Ref{Zone: path.Base(i.Zone), Name: i.Name},
		Profile: i.Labels[labelProfile],
		Variant: i.Labels[labelVariant],
		Type:    path.Base(i.MachineType),
		Spot:    i.Scheduling.ProvisioningModel == "SPOT",
		Created: i.CreationTimestamp,
	}
	switch i.Status {
	case "PROVISIONING", "STAGING", "RUNNING":
	default:
		vm.Stopped = true
	}
	var err error
	if vm.Orders, err = i.orders(); err != nil {
		return vm, fmt.Errorf("orders of %s: %w", vm.Ref, err)
	}
	return vm, nil
}

// The types of Google's operations that begin or end a VM. The last two are Google's own: it takes a Spot VM back, and it deletes a VM after
// its maximum run time.
const (
	opInsert    = "insert"
	opDelete    = "delete"
	opPreempted = "compute.instances.preempted"
	opDeferred  = "compute.instances.deferredDelete"
)

// kept is how long Google keeps finished operations at least. Usually it is up to 14 days.
const kept = time.Hour

type pastOperation struct {
	operation
	Target string    `json:"targetLink"` // a URL
	At     time.Time `json:"insertTime"`
	End    time.Time `json:"endTime"`
}

// operations lists those of one type in the zones of the fleet.
func (g *Google) operations(ctx context.Context, kind string) ([]pastOperation, error) {
	var all []pastOperation
	for _, zone := range g.settings.Zones {
		q := url.Values{"filter": {fmt.Sprintf("operationType=%q", kind)}}
		for {
			var reply struct {
				Items         []pastOperation `json:"items"`
				NextPageToken string          `json:"nextPageToken"`
			}
			err := g.call(ctx, http.MethodGet, "/zones/"+zone+"/operations?"+q.Encode(), nil, &reply)
			if isStatus(err, http.StatusForbidden) {
				return nil, fmt.Errorf("list the operations: %w: %w", cloud.ErrForbidden, err)
			}
			if err != nil {
				return nil, fmt.Errorf("list the operations of %s: %w", zone, err)
			}
			all = append(all, reply.Items...)
			if reply.NextPageToken == "" {
				break
			}
			q.Set("pageToken", reply.NextPageToken)
		}
	}
	return all, nil
}

// Taken asks for Google's operations. They are the only trace of a Spot VM that is gone.
func (g *Google) Taken(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	all, err := g.operations(ctx, opPreempted)
	if err != nil {
		return nil, err
	}
	taken := map[string]time.Time{}
	for _, o := range all {
		if !o.At.Before(since) {
			taken[path.Base(o.Target)] = o.At
		}
	}
	return taken, nil
}

// Lives puts the VMs together from Google's operations. Google promises to keep these for an hour only, so the oldest one of any VM or disk
// shows how far back the list goes.
func (g *Google) Lives(ctx context.Context) (map[string]cloud.Life, time.Time, error) {
	lives, since := map[string]cloud.Life{}, time.Now().Add(-kept)
	failed := map[string]bool{}
	for _, kind := range []string{opInsert, opDelete, opPreempted, opDeferred} {
		all, err := g.operations(ctx, kind)
		if err != nil {
			return nil, time.Time{}, err
		}
		for _, o := range all {
			if o.At.Before(since) {
				since = o.At
			}
			if !strings.Contains(o.Target, "/instances/") {
				continue
			}
			name := path.Base(o.Target)
			wrong := o.Error != nil && len(o.Error.Errors) > 0
			life := lives[name]
			switch {
			case kind == opInsert && wrong:
				failed[name] = true // no VM, except if something ended it
				continue
			case kind == opInsert:
				life.From = o.At
			case wrong || o.Status != "DONE":
				continue // it does not say when the VM was gone
			case o.End.After(life.Until):
				life.Until = o.End
			}
			lives[name] = life
		}
	}
	for name := range failed {
		// The controller deletes what may be left of a failed creation within minutes.
		if lives[name].From.IsZero() {
			delete(lives, name)
		}
	}
	return lives, since, nil
}

// Send replaces the orders. Google knows no change of a single key, so everything else is written back as it is.
func (g *Google) Send(ctx context.Context, vm cloud.Ref, orders cloud.Orders) error {
	text, err := json.Marshal(orders)
	if err != nil {
		return err
	}
	var i instance
	err = g.call(ctx, http.MethodGet, instancePath(vm), nil, &i)
	if err == nil {
		items := slices.DeleteFunc(i.Metadata.Items, func(m metadataItem) bool { return m.Key == OrdersKey })
		// The fingerprint makes Google refuse the change if something else has changed the metadata since.
		m := metadata{i.Metadata.Fingerprint, append(items, metadataItem{OrdersKey, string(text)})}
		var op operation
		if err = g.call(ctx, http.MethodPost, instancePath(vm)+"/setMetadata", m, &op); err == nil {
			err = g.finish(ctx, vm.Zone, op)
		}
	}
	if isStatus(err, http.StatusNotFound) {
		err = cloud.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("orders for %s: %w", vm, err)
	}
	return nil
}

// Report reads the guest attribute. Google allows about 10 of these calls per minute and VM.
func (g *Google) Report(ctx context.Context, vm cloud.Ref) (*cloud.Report, error) {
	var reply struct {
		QueryValue struct {
			Items []struct {
				Value string `json:"value"`
			} `json:"items"`
		} `json:"queryValue"`
	}
	query := "/getGuestAttributes?queryPath=" + ReportPath
	err := g.call(ctx, http.MethodGet, instancePath(vm)+query, nil, &reply)
	if isStatus(err, http.StatusNotFound) || err == nil && len(reply.QueryValue.Items) == 0 {
		return nil, nil // also when the VM is gone, which the list says
	}
	if err != nil {
		return nil, fmt.Errorf("report of %s: %w", vm, err)
	}
	var r cloud.Report
	if err := json.Unmarshal([]byte(reply.QueryValue.Items[0].Value), &r); err != nil {
		return nil, fmt.Errorf("report of %s: %w", vm, err)
	}
	return &r, nil
}
