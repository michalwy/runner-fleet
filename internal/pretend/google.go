package pretend

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	createTime   = 12 * time.Second
	bootTime     = 45 * time.Second // from the request until the agent runs
	changeTime   = 4600 * time.Millisecond
	deliverTime  = 1800 * time.Millisecond // until changed metadata reach the VM
	deleteTime   = 45 * time.Second
	largestValue = 256 * 1024
	readsPerMin  = 10
)

// Google pretends to be Compute Engine with its metadata servers. The project is my-ci-project.
type Google struct {
	// Boot is called in a goroutine of its own when a VM has started. The context ends when the VM is gone.
	Boot func(ctx context.Context, vm *Machine)
	// Full says that there is no capacity.
	Full func(zone, machineType string, spot bool) bool
	// Prices says what a Spot VM costs in a region, 0 if that is not known. Nil: the caller may not know it.
	Prices func(machineType, region string) float64
	// Silent is a zone that does not answer, so its VMs are missing in the list.
	Silent string
	// Secretive refuses to list the operations.
	Secretive bool
	// Forgets is after what time an operation is not listed any more. Zero means never.
	Forgets time.Duration

	state
	vms    map[string]*Machine // by zone/name
	ops    map[string]*op
	events []event
	last   int
	all    []*Machine // also those that are gone
	Faults []string   // what the caller did wrong
}

type op struct {
	done time.Time
	err  map[string]any
}

// event is an operation of the past. The operations that somebody waits for are in ops.
type event struct {
	kind, zone, vm string
	at, end        time.Time
	err            map[string]any
}

func (c *Google) note(kind string, m *Machine, after time.Duration, err map[string]any) {
	c.events = append(c.events, event{kind, m.Zone, m.Name, time.Now(), time.Now().Add(after), err})
}

// Machine is a VM.
type Machine struct {
	Zone, Name string
	Type       string
	Spot       bool
	Created    time.Time
	Gone       time.Time
	Body       map[string]any // of the request that created it

	google    *Google
	full      bool // it never existed, because there was no capacity
	status    string
	labels    map[string]string
	items     []item
	version   int
	delivered int // the version that the VM can see
	guest     map[string]string
	reads     []time.Time
	preempted bool      // it has the notice
	taken     time.Time // when Google decided to take it back
	stop      context.CancelFunc
}

type item struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type meta struct {
	Fingerprint string `json:"fingerprint"`
	Items       []item `json:"items"`
}

// NewGoogle returns a cloud without VMs.
func NewGoogle() *Google { return &Google{vms: map[string]*Machine{}, ops: map[string]*op{}} }

// VMs returns the names of those that exist, as zone/name.
func (c *Google) VMs() []string {
	c.Lock()
	defer c.Unlock()
	names := slices.Sorted(maps.Keys(c.vms))
	return slices.DeleteFunc(names, func(name string) bool { return c.vms[name].full })
}

// All returns every VM that was ever created, in that order.
func (c *Google) All() []*Machine {
	c.Lock()
	defer c.Unlock()
	return slices.Clone(c.all)
}

func refuse(status int, reason, message string) (int, any) {
	return status, map[string]any{"error": map[string]any{
		"message": message, "errors": []any{map[string]any{"reason": reason}},
	}}
}

func (c *Google) operation(after time.Duration, err map[string]any) (int, any) {
	c.last++
	name := fmt.Sprintf("op-%d", c.last)
	c.ops[name] = &op{time.Now().Add(after), err}
	return 200, map[string]any{"name": name, "status": "RUNNING"}
}

// Handler serves the API below /compute/v1 and the metadata server of each VM below /metadata/{zone}/{name}.
func (c *Google) Handler() http.Handler {
	mux := http.NewServeMux()
	const project = "/compute/v1/projects/my-ci-project"
	const zone = project + "/zones/{zone}"
	answer := func(pattern string, f func(r *http.Request) (int, any)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			c.Lock()
			status, body := f(r)
			c.Unlock()
			respond(w, status, body)
		})
	}
	withVM := func(f func(r *http.Request, m *Machine) (int, any)) func(r *http.Request) (int, any) {
		return func(r *http.Request) (int, any) {
			if m := c.vms[r.PathValue("zone")+"/"+r.PathValue("name")]; m != nil {
				return f(r, m)
			}
			return refuse(404, "notFound", "The resource was not found")
		}
	}
	mux.HandleFunc("POST "+zone+"/operations/{op}/wait", func(w http.ResponseWriter, r *http.Request) {
		c.Lock()
		o := c.ops[r.PathValue("op")]
		c.Unlock()
		select {
		case <-time.After(time.Until(o.done)):
			reply := map[string]any{"name": r.PathValue("op"), "status": "DONE"}
			if o.err != nil {
				reply["error"] = map[string]any{"errors": []any{o.err}}
			}
			respond(w, 200, reply)
		case <-r.Context().Done():
		}
	})
	answer("POST /compute/beta/projects/my-ci-project/regions/{region}/advice/capacityHistory", func(r *http.Request) (int, any) {
		if c.Prices == nil {
			return refuse(403, "forbidden", "Required 'compute.advice.capacityHistory' permission for 'projects/my-ci-project'")
		}
		type request struct {
			Instance struct {
				MachineType string
				Scheduling  struct{ ProvisioningModel string }
			} `json:"instanceProperties"`
			Types []string
		}
		q := read[request](r)
		if q.Instance.Scheduling.ProvisioningModel != "SPOT" || !slices.Contains(q.Types, "PRICE") {
			return refuse(400, "invalid", "Invalid value")
		}
		var history []any
		add := func(ago time.Duration, usd float64) {
			whole, part := math.Modf(usd)
			price := map[string]any{"currencyCode": "USD", "nanos": math.Round(part * 1e9)}
			if whole > 0 {
				price["units"] = fmt.Sprint(whole)
			}
			from := time.Now().Add(-ago)
			history = append(history, map[string]any{"interval": map[string]any{"startTime": from, "endTime": from.Add(24 * time.Hour)}, "listPrice": price})
		}
		if usd := c.Prices(q.Instance.MachineType, r.PathValue("region")); usd > 0 {
			add(48*time.Hour, 9.5)
			add(12*time.Hour, usd)
			add(72*time.Hour, 0.001)
		}
		return 200, map[string]any{"machineType": q.Instance.MachineType, "priceHistory": history}
	})
	answer("GET "+zone+"/operations", func(r *http.Request) (int, any) {
		if c.Secretive {
			return refuse(403, "forbidden", "Required 'compute.zoneOperations.list' permission")
		}
		kind, ok := strings.CutPrefix(r.URL.Query().Get("filter"), "operationType=")
		if !ok {
			return refuse(400, "invalid", "Invalid value for field 'filter'")
		}
		kind = strings.Trim(kind, `"`)
		var found []any
		for _, e := range c.events {
			if e.kind != kind || e.zone != r.PathValue("zone") || c.Forgets > 0 && time.Since(e.at) > c.Forgets {
				continue
			}
			o := map[string]any{
				"operationType": kind, "insertTime": e.at, "status": "RUNNING",
				"targetLink": "https://www.googleapis.com/compute/v1/projects/my-ci-project/zones/" + e.zone + "/instances/" + e.vm,
			}
			if !e.end.After(time.Now()) {
				o["status"], o["endTime"] = "DONE", e.end
				if e.err != nil {
					o["error"] = map[string]any{"errors": []any{e.err}}
				}
			}
			found = append(found, o)
		}
		// Two on each page. The first page is empty, which Google's filters can do too.
		page, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		reply := map[string]any{}
		if page > 0 {
			reply["items"] = found[min(2*(page-1), len(found)):min(2*page, len(found))]
		}
		if 2*page < len(found) {
			reply["nextPageToken"] = strconv.Itoa(page + 1)
		}
		return 200, reply
	})
	answer("POST "+zone+"/instances", c.create)
	answer("GET "+project+"/aggregated/instances", func(r *http.Request) (int, any) {
		label, value, _ := strings.Cut(strings.TrimPrefix(r.URL.Query().Get("filter"), "labels."), "=")
		items := map[string]any{"zones/us-central1-a": map[string]any{"warning": map[string]any{"code": "NO_RESULTS_ON_PAGE"}}}
		byZone := map[string][]any{}
		for _, name := range slices.Sorted(maps.Keys(c.vms)) {
			if m := c.vms[name]; m.labels[label] == value {
				byZone[m.Zone] = append(byZone[m.Zone], m.json())
			}
		}
		if c.Silent != "" {
			items["zones/"+c.Silent] = map[string]any{"warning": map[string]any{"code": "UNREACHABLE"}}
			delete(byZone, c.Silent)
		}
		for z, vms := range byZone {
			items["zones/"+z] = map[string]any{"instances": vms}
		}
		return 200, map[string]any{"items": items}
	})
	answer("GET "+zone+"/instances/{name}", withVM(func(_ *http.Request, m *Machine) (int, any) { return 200, m.json() }))
	answer("DELETE "+zone+"/instances/{name}", withVM(func(_ *http.Request, m *Machine) (int, any) {
		m.end(deleteTime)
		c.note("delete", m, deleteTime, nil)
		return c.operation(deleteTime, nil)
	}))
	answer("POST "+zone+"/instances/{name}/setMetadata", withVM(func(r *http.Request, m *Machine) (int, any) {
		change := read[meta](r)
		if change.Fingerprint != strconv.Itoa(m.version) {
			return refuse(412, "conditionNotMet", "Supplied fingerprint does not match current metadata fingerprint.")
		}
		for _, i := range change.Items {
			if len(i.Value) > largestValue {
				return refuse(400, "invalid", "Value for field is too large")
			}
		}
		m.items = change.Items
		m.version++
		version := m.version
		time.AfterFunc(deliverTime, func() {
			c.Lock()
			defer c.Unlock()
			m.delivered = max(m.delivered, version)
			c.change()
		})
		return c.operation(changeTime, nil)
	}))
	answer("GET "+zone+"/instances/{name}/getGuestAttributes", withVM(func(r *http.Request, m *Machine) (int, any) {
		m.reads = append(slices.DeleteFunc(m.reads, func(t time.Time) bool { return time.Since(t) >= time.Minute }), time.Now())
		if len(m.reads) > readsPerMin {
			c.Faults = append(c.Faults, fmt.Sprintf("%d reads of the guest attributes of %s in one minute", len(m.reads), m.Name))
			return refuse(429, "rateLimitExceeded", "Too many requests")
		}
		value, ok := m.guest[r.URL.Query().Get("queryPath")]
		if !ok {
			return refuse(404, "notFound", "The resource was not found")
		}
		return 200, map[string]any{"queryValue": map[string]any{"items": []any{map[string]any{"value": value}}}}
	}))
	mux.HandleFunc("/metadata/{zone}/{name}/computeMetadata/v1/instance/", c.metadata)
	return mux
}

func (c *Google) create(r *http.Request) (int, any) {
	body := read[map[string]any](r)
	schedule := body["scheduling"].(map[string]any)
	zone := r.PathValue("zone")
	m := &Machine{
		Zone: zone, Name: body["name"].(string), Created: time.Now(), Body: body,
		Type:   strings.TrimPrefix(body["machineType"].(string), "zones/"+zone+"/machineTypes/"),
		Spot:   schedule["provisioningModel"] == "SPOT",
		google: c, status: "STAGING", labels: map[string]string{}, guest: map[string]string{}, version: 1, delivered: 1,
	}
	for k, v := range body["labels"].(map[string]any) {
		m.labels[k] = v.(string)
	}
	for _, i := range body["metadata"].(map[string]any)["items"].([]any) {
		i := i.(map[string]any)
		m.items = append(m.items, item{i["key"].(string), i["value"].(string)})
	}
	key := m.Zone + "/" + m.Name
	if c.vms[key] != nil {
		return refuse(409, "alreadyExists", "The resource already exists")
	}
	if c.Full != nil && c.Full(m.Zone, m.Type, m.Spot) {
		full := map[string]any{
			"code": "ZONE_RESOURCE_POOL_EXHAUSTED", "message": "The zone does not have enough resources available.",
		}
		c.note("insert", m, createTime, full)
		// For a moment before the operation ends with the error, the list has a VM that stops.
		m.stop, m.full = func() {}, true
		time.AfterFunc(createTime-time.Second, func() {
			c.Lock()
			defer c.Unlock()
			c.vms[key] = m
			m.end(2 * time.Second)
		})
		return c.operation(createTime, full)
	}
	c.note("insert", m, createTime, nil)
	c.vms[key] = m
	c.all = append(c.all, m)
	ctx, stop := context.WithCancel(context.Background())
	m.stop = stop
	seconds, _ := strconv.Atoi(schedule["maxRunDuration"].(map[string]any)["seconds"].(string))
	limit := time.AfterFunc(time.Duration(seconds)*time.Second, func() {
		c.Lock()
		defer c.Unlock()
		if m.status != "STOPPING" {
			c.note("compute.instances.deferredDelete", m, deleteTime, nil)
		}
		m.end(deleteTime)
	})
	context.AfterFunc(ctx, func() { limit.Stop() })
	time.AfterFunc(createTime, func() {
		c.Lock()
		defer c.Unlock()
		if m.status == "STAGING" {
			m.status = "RUNNING"
		}
	})
	boot := time.AfterFunc(bootTime, func() {
		if c.Boot != nil && ctx.Err() == nil {
			c.Boot(ctx, m)
		}
	})
	context.AfterFunc(ctx, func() { boot.Stop() })
	return c.operation(createTime, nil)
}

func (m *Machine) json() map[string]any {
	return map[string]any{
		"name": m.Name, "zone": "https://www.googleapis.com/compute/v1/projects/my-ci-project/zones/" + m.Zone,
		"status": m.status, "creationTimestamp": m.Created, "labels": m.labels,
		"machineType": "https://www.googleapis.com/compute/v1/projects/my-ci-project/zones/" + m.Zone + "/machineTypes/" + m.Type,
		"scheduling":  m.Body["scheduling"],
		"metadata":    meta{strconv.Itoa(m.version), m.items},
	}
}

// end stops the VM now and removes it after a while. The lock must be held.
func (m *Machine) end(after time.Duration) {
	if m.status == "STOPPING" {
		return
	}
	m.status = "STOPPING"
	m.stop()
	time.AfterFunc(after, func() {
		m.google.Lock()
		defer m.google.Unlock()
		if m.google.vms[m.Zone+"/"+m.Name] == m {
			delete(m.google.vms, m.Zone+"/"+m.Name)
			m.Gone = time.Now()
		}
		m.google.change()
	})
	m.google.change()
}

// Vanish takes the VM back without a word.
func (m *Machine) Vanish() {
	m.google.Lock()
	defer m.google.Unlock()
	if m.taken.IsZero() && m.Gone.IsZero() {
		m.taken = time.Now()
		m.google.note("compute.instances.preempted", m, 0, nil)
	}
	m.end(0)
}

// Shutdown is what the VM does when a program on it calls poweroff. It stays in the list.
func (m *Machine) Shutdown() {
	m.google.Lock()
	defer m.google.Unlock()
	if m.status != "STOPPING" {
		m.stop()
		m.status = "TERMINATED"
	}
}

// Preempt takes a Spot VM back: a notice, and the end 30 seconds later.
func (m *Machine) Preempt() {
	m.google.Lock()
	defer m.google.Unlock()
	if !m.taken.IsZero() || m.status == "STOPPING" {
		return // it goes already
	}
	m.preempted, m.taken = true, time.Now()
	m.google.note("compute.instances.preempted", m, 30*time.Second, nil)
	m.google.change()
	time.AfterFunc(30*time.Second, m.Vanish)
}

// MetadataURL is what http://metadata.google.internal is for this VM.
func (m *Machine) MetadataURL(base string) string { return base + "/metadata/" + m.Zone + "/" + m.Name }

// metadata serves the metadata server of one VM: attributes that can be waited for, and guest attributes.
func (c *Google) metadata(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Metadata-Flavor") != "Google" {
		respond(w, http.StatusForbidden, nil)
		return
	}
	c.Lock()
	defer c.Unlock()
	m := c.vms[r.PathValue("zone")+"/"+r.PathValue("name")]
	if m == nil {
		respond(w, http.StatusNotFound, nil)
		return
	}
	_, path, _ := strings.Cut(r.URL.Path, "/computeMetadata/v1/instance/")
	if key, ok := strings.CutPrefix(path, "guest-attributes/"); ok && r.Method == http.MethodPut {
		b, _ := io.ReadAll(r.Body)
		if len(b) > largestValue {
			respond(w, http.StatusRequestEntityTooLarge, nil)
			return
		}
		m.guest[key] = string(b)
		return
	}
	q := r.URL.Query()
	seconds, _ := strconv.Atoi(q.Get("timeout_sec"))
	limit := make(<-chan time.Time)
	if seconds > 0 {
		limit = time.After(time.Duration(seconds) * time.Second)
	}
	for {
		value, etag, ok := m.value(path)
		if !ok {
			respond(w, http.StatusNotFound, nil)
			return
		}
		if q.Get("wait_for_change") != "true" || q.Get("last_etag") != etag || !c.wait(r.Context(), limit) {
			w.Header().Set("ETag", etag)
			_, _ = io.WriteString(w, value)
			return
		}
	}
}

func (m *Machine) value(path string) (value, etag string, ok bool) {
	if path == "preempted" {
		return strings.ToUpper(strconv.FormatBool(m.preempted)), strconv.FormatBool(m.preempted), true
	}
	key, ok := strings.CutPrefix(path, "attributes/")
	i := slices.IndexFunc(m.items, func(i item) bool { return i.Key == key })
	if !ok || i < 0 {
		return "", "", false
	}
	// Newer values are on their way. The old one is not kept, so the VM sees them with the old tag and asks again.
	return m.items[i].Value, strconv.Itoa(m.delivered), true
}
