package pretend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	verdaRunTime  = 25 * time.Second // from the request until the VM runs
	verdaBootTime = 90 * time.Second // from the request until the agent runs, which is installed first
	verdaEndTime  = 10 * time.Second // from the order until it is gone
	verdaCalls    = 60               // for each method and path in a minute
	verdaPage     = 3                // objects on a page of the bucket
)

// Verda pretends to be Verda with its object storage. The bucket is my-ci-mailbox, and there is a bundle in it.
type Verda struct {
	// Boot is called in a goroutine of its own when a VM has installed itself. The context ends when the VM is off or gone.
	Boot func(ctx context.Context, vm *Server)
	// Full says that a type is not in stock, and Taken that somebody else takes the last one before the order comes.
	Full, Taken func(location, instanceType string, spot bool) bool
	// Prices says what a Spot VM costs. Nil: 0.1.
	Prices func(instanceType string) float64
	// Balance is what is left of the money.
	Balance float64
	// Silent makes every call fail, those for the bucket included.
	Silent bool
	// Late is how long a new VM is missing in the list.
	Late time.Duration

	state
	all     []*Server // also those that are gone
	disks   []*Disk
	keys    []map[string]string // for SSH
	objects map[string]stored
	tokens  map[string]time.Time // and their ends
	calls   map[string][]time.Time
	good    map[string]bool // links whose signature was checked: an agent uses the same one all the time
	last    int
	version int
	Faults  []string // what the caller did wrong
}

type stored struct {
	object
	written time.Time
}

// Server is a VM.
type Server struct {
	ID, Zone, Name string
	Type           string
	Spot           bool
	Created        time.Time
	Gone           time.Time
	Links          string // the content of the agent's file
	Body           map[string]any

	verda  *Verda
	status string
	tags   []any
	disk   *Disk
	stop   context.CancelFunc
}

// Disk is a volume.
type Disk struct {
	ID, Name, Status string
	Created          time.Time
	server           string
	tags             []any
	onEviction       string
}

// NewVerda returns a cloud without VMs.
func NewVerda() *Verda {
	v := &Verda{Balance: 100, objects: map[string]stored{}, tokens: map[string]time.Time{}, calls: map[string][]time.Time{}, good: map[string]bool{}}
	for _, part := range []string{"tools.tar", "job-image.tar.zst"} {
		v.objects["runner-fleet/bundle/"+part] = stored{object{[]byte(part), `"0"`}, time.Now()}
	}
	return v
}

// VMs returns the names of those that exist, also if they are off, as zone/name.
func (c *Verda) VMs() (names []string) {
	c.Lock()
	defer c.Unlock()
	for _, s := range c.all {
		if s.Gone.IsZero() {
			names = append(names, s.Zone+"/"+s.Name)
		}
	}
	slices.Sort(names)
	return names
}

// All returns every VM that was ever created, in that order.
func (c *Verda) All() []*Server {
	c.Lock()
	defer c.Unlock()
	return slices.Clone(c.all)
}

// Disks returns the names of the disks that exist, with their status. One in the trash costs too.
func (c *Verda) Disks() (names []string) {
	c.Lock()
	defer c.Unlock()
	for _, d := range c.disks {
		names = append(names, d.Name+" "+d.Status)
	}
	return names
}

// SSHKeys returns the names of the keys.
func (c *Verda) SSHKeys() (names []string) {
	c.Lock()
	defer c.Unlock()
	for _, k := range c.keys {
		names = append(names, k["name"])
	}
	return names
}

// RemoveSSHKeys deletes all.
func (c *Verda) RemoveSSHKeys() {
	c.Lock()
	defer c.Unlock()
	c.keys = nil
}

// AddDisk puts a disk without a VM there.
func (c *Verda) AddDisk(name, status, fleet string, created time.Time) {
	c.Lock()
	defer c.Unlock()
	c.last++
	c.disks = append(c.disks, &Disk{
		ID: fmt.Sprintf("disk-%d", c.last), Name: name, Status: status, Created: created, tags: []any{map[string]any{"key": "runner-fleet", "value": fleet}},
	})
}

// Objects returns the names of everything in the bucket.
func (c *Verda) Objects() []string {
	c.Lock()
	defer c.Unlock()
	return slices.Sorted(maps.Keys(c.objects))
}

// RemoveObject deletes one.
func (c *Verda) RemoveObject(key string) {
	c.Lock()
	defer c.Unlock()
	delete(c.objects, key)
}

func (c *Verda) fault(format string, args ...any) {
	c.Faults = append(c.Faults, fmt.Sprintf(format, args...))
}

// Vanish takes the VM back without a word, as Verda does with a Spot VM.
func (s *Server) Vanish() {
	s.verda.Lock()
	defer s.verda.Unlock()
	if s.Gone.IsZero() {
		s.gone()
		s.disk.end(s.verda, s.disk.onEviction)
	}
}

// Shutdown is what the VM does when a program on it calls poweroff. It still costs then.
func (s *Server) Shutdown() {
	s.verda.Lock()
	defer s.verda.Unlock()
	if s.Gone.IsZero() {
		s.stop()
		s.status = "offline"
	}
}

func (s *Server) gone() {
	s.stop()
	s.status, s.Gone = "discontinued", time.Now()
}

func (d *Disk) end(c *Verda, how string) {
	d.server = ""
	switch how {
	case "delete_permanently":
		c.disks = slices.DeleteFunc(c.disks, func(o *Disk) bool { return o == d })
	case "move_to_trash":
		d.Status = "deleted"
	default:
		d.Status = "detached"
	}
}

func (s *Server) json() map[string]any {
	body := map[string]any{
		"id": s.ID, "hostname": s.Name, "status": s.status, "created_at": s.Created.UTC().Format(time.RFC3339), "instance_type": s.Type, "location": s.Zone,
		"is_spot": s.Spot, "os_volume_id": nil, "tags": s.tags, "ip": nil, "price_per_hour": 0.1,
	}
	if time.Since(s.Created) > verdaRunTime/2 { // it is not known at first
		body["os_volume_id"] = s.disk.ID
	}
	return body
}

// Handler serves the API below /verda/v1 and the bucket below /verda/s3.
func (c *Verda) Handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("POST /verda/v1/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		b := read[map[string]string](r)
		if b["grant_type"] != "client_credentials" || b["client_id"] != "client" || b["client_secret"] != "pretended" {
			refuseVerda(w, 401, "unauthorized_request")
			return
		}
		c.last++
		token := fmt.Sprintf("token-%d", c.last)
		c.tokens[token] = time.Now().Add(time.Hour)
		respond(w, 200, map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 3600})
	})
	api.HandleFunc("GET /verda/v1/balance", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 200, map[string]any{"amount": c.Balance, "currency": "usd"})
	})
	api.HandleFunc("GET /verda/v1/sshkeys", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 200, append([]map[string]string{}, c.keys...))
	})
	api.HandleFunc("POST /verda/v1/sshkeys", func(w http.ResponseWriter, r *http.Request) {
		b := read[map[string]string](r)
		if b["name"] == "" || !publicKey.MatchString(b["key"]) {
			c.fault("not a public key: %v", b)
			refuseVerda(w, 400, "invalid_request")
			return
		}
		c.last++
		id := fmt.Sprintf("key-%d", c.last)
		c.keys = append(c.keys, map[string]string{"id": id, "name": b["name"], "key": b["key"]})
		w.WriteHeader(201)
		_, _ = io.WriteString(w, id)
	})
	api.HandleFunc("GET /verda/v1/instance-types", func(w http.ResponseWriter, _ *http.Request) {
		var all []any
		for i, kind := range []string{"CPU-TURIN.4V.16G", "CPU-TURIN.8V.32G"} {
			price := 0.1
			if c.Prices != nil {
				price = c.Prices(kind)
			}
			one := map[string]any{"instance_type": kind, "spot_price": price, "price_per_hour": 0.4}
			if i == 0 {
				one["spot_price"] = strconv.FormatFloat(price, 'f', -1, 64) // Verda writes some as text
			}
			all = append(all, one)
		}
		respond(w, 200, all)
	})
	api.HandleFunc("GET /verda/v1/instance-availability", func(w http.ResponseWriter, r *http.Request) {
		spot, err := strconv.ParseBool(r.URL.Query().Get("isSpot"))
		if err != nil {
			c.fault("isSpot is missing")
		}
		var all []any
		for _, l := range []string{"FIN-01", "FIN-03", "ICE-01", "us-southwest-1"} {
			kinds := []string{}
			for _, kind := range []string{"CPU-TURIN.4V.16G", "CPU-TURIN.8V.32G"} {
				if c.Full == nil || !c.Full(l, kind, spot) {
					kinds = append(kinds, kind)
				}
			}
			all = append(all, map[string]any{"location_code": l, "availabilities": kinds})
		}
		respond(w, 200, all)
	})
	api.HandleFunc("POST /verda/v1/instances", c.deploy)
	api.HandleFunc("GET /verda/v1/instances", func(w http.ResponseWriter, _ *http.Request) {
		all := []any{}
		for _, s := range c.all {
			if s.Gone.IsZero() && time.Since(s.Created) >= c.Late {
				all = append(all, s.json())
			}
		}
		respond(w, 200, all)
	})
	api.HandleFunc("GET /verda/v1/instances/{id}", func(w http.ResponseWriter, r *http.Request) {
		if s := c.server(r.PathValue("id")); s != nil {
			respond(w, 200, s.json())
			return
		}
		refuseVerda(w, 404, "not_found")
	})
	api.HandleFunc("PUT /verda/v1/instances", c.act)
	volumes := func(trash bool) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			all := []any{}
			for _, d := range c.disks {
				if (d.Status == "deleted") == trash {
					one := map[string]any{"id": d.ID, "name": d.Name, "status": d.Status, "created_at": d.Created.UTC().Format(time.RFC3339), "tags": d.tags, "is_os_volume": true, "instance_id": nil}
					if d.server != "" {
						one["instance_id"] = d.server
					}
					all = append(all, one)
				}
			}
			respond(w, 200, all)
		}
	}
	api.HandleFunc("GET /verda/v1/volumes", volumes(false))
	api.HandleFunc("GET /verda/v1/volumes/trash", volumes(true))
	api.HandleFunc("DELETE /verda/v1/volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		i := slices.IndexFunc(c.disks, func(d *Disk) bool { return d.ID == r.PathValue("id") })
		switch b := read[map[string]bool](r); {
		case i < 0:
			refuseVerda(w, 404, "not_found")
		case c.disks[i].server != "":
			refuseVerda(w, 400, "invalid_request")
		case b["is_permanent"]:
			c.disks[i].end(c, "delete_permanently")
			w.WriteHeader(202)
		default:
			c.disks[i].end(c, "move_to_trash")
			w.WriteHeader(202)
		}
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /verda/s3/my-ci-mailbox", c.listObjects)
	mux.HandleFunc("/verda/s3/my-ci-mailbox/{key...}", c.object)
	mux.HandleFunc("/verda/v1/", func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !strings.HasSuffix(r.URL.Path, "/oauth2/token") && !time.Now().Before(c.tokens[token]) {
			refuseVerda(w, 401, "unauthorized_request")
			return
		}
		path := r.Method + " " + r.URL.Path
		c.calls[path] = append(slices.DeleteFunc(c.calls[path], func(at time.Time) bool { return time.Since(at) >= time.Minute }), time.Now())
		if len(c.calls[path]) > verdaCalls {
			refuseVerda(w, 429, "rate_limit_exceeded")
			return
		}
		api.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.Lock()
		defer c.Unlock()
		if c.Silent {
			respond(w, 503, nil)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func refuseVerda(w http.ResponseWriter, status int, code string, message ...string) {
	respond(w, status, map[string]any{"code": code, "message": strings.Join(append([]string{"pretended"}, message...), ": ")})
}

func (c *Verda) server(id string) *Server {
	i := slices.IndexFunc(c.all, func(s *Server) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return c.all[i]
}

var (
	linksFile = regexp.MustCompile(`(?s)> /etc/runner-fleet/mailbox.json << 'END'\n(.*?)\nEND\n`)
	publicKey = regexp.MustCompile(`^ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI[A-Za-z0-9+/]{43} \S+$`)
	link      = regexp.MustCompile(`'(https?://[^']*)'`)
)

func (c *Verda) deploy(w http.ResponseWriter, r *http.Request) {
	b := read[map[string]any](r)
	text := func(key string) string { s, _ := b[key].(string); return s }
	script, disk := text("startup_script"), map[string]any{}
	if d, ok := b["os_volume"].(map[string]any); ok {
		disk = d
	}
	diskText := func(key string) string { s, _ := disk[key].(string); return s }
	labels, _ := b["tags"].([]any)
	diskLabels, _ := disk["tags"].([]any)
	spot, _ := b["is_spot"].(bool)
	keys, _ := b["ssh_key_ids"].([]any)
	file, inside := linksFile.FindStringSubmatch(script), minutes.FindStringSubmatch(script)
	size, _ := disk["size"].(float64)
	switch {
	case text("location_code") == "", text("hostname") == "", text("description") == "", text("image") != "24.04.base", len(labels) == 0, len(labels) > 10,
		!strings.HasPrefix(script, "#!"), len(script) > 65536, diskText("name") == "", size < 30, len(diskLabels) == 0,
		(diskText("on_spot_discontinue") != "") != spot, b["spot_min_commitment"] == true && !spot:
		c.fault("a wrong order: %v", b)
		refuseVerda(w, 400, "invalid_request")
		return
	case len(keys) == 0:
		refuseVerda(w, 400, "invalid_request", "SSH keys must be provided if image is not an OS volume")
		return
	case slices.ContainsFunc(keys, func(id any) bool {
		return !slices.ContainsFunc(c.keys, func(k map[string]string) bool { return k["id"] == id })
	}):
		refuseVerda(w, 400, "invalid_request", "there is no such SSH key")
		return
	case file == nil, inside == nil:
		c.fault("%s has no mailbox or does not plan its own end", text("hostname"))
		refuseVerda(w, 400, "invalid_request")
		return
	case c.Taken != nil && c.Taken(text("location_code"), text("instance_type"), spot):
		if c.last%2 == 0 {
			refuseVerda(w, 429, "too_many_requests")
		} else {
			refuseVerda(w, 503, "no_capacity")
		}
		c.last++
		return
	}
	if slices.ContainsFunc(c.all, func(s *Server) bool { return s.Name == text("hostname") }) {
		c.fault("%s was ordered twice", text("hostname"))
	}
	c.last++
	d := &Disk{ID: fmt.Sprintf("disk-%d", c.last), Name: diskText("name"), Status: "attached", Created: time.Now(), tags: diskLabels, onEviction: diskText("on_spot_discontinue")}
	s := &Server{
		ID: fmt.Sprintf("server-%d", c.last), Zone: text("location_code"), Name: text("hostname"), Type: text("instance_type"), Spot: spot, Created: time.Now(),
		Links: file[1], Body: b, verda: c, status: "provisioning", tags: labels, disk: d,
	}
	d.server = s.ID
	c.all, c.disks = append(c.all, s), append(c.disks, d)
	ctx, stop := context.WithCancel(context.Background())
	s.stop = stop
	after := func(d time.Duration, f func()) {
		timer := time.AfterFunc(d, f)
		context.AfterFunc(ctx, func() { timer.Stop() })
	}
	after(verdaRunTime, func() {
		c.Lock()
		defer c.Unlock()
		if s.status == "provisioning" {
			s.status = "running"
		}
	})
	after(verdaBootTime, func() {
		c.Lock()
		for _, l := range link.FindAllStringSubmatch(script, -1) { // what the start script fetches, and the log that it leaves
			method := http.MethodGet
			if strings.Contains(l[1], "/install.log?") {
				method = http.MethodPut
			}
			if req, err := http.NewRequestWithContext(ctx, method, l[1], nil); err != nil || !c.signed(req) {
				c.fault("%s: a link in the script is not good for %s", s.Name, method)
			}
		}
		c.Unlock()
		if c.Boot != nil && ctx.Err() == nil {
			c.Boot(ctx, s)
		}
	})
	n, _ := strconv.Atoi(inside[1])
	after(time.Duration(n)*time.Minute, s.Shutdown)
	w.WriteHeader(202)
	_, _ = io.WriteString(w, s.ID)
}

func (c *Verda) act(w http.ResponseWriter, r *http.Request) {
	b := read[struct {
		Action    string
		ID        []string
		Volumes   []string `json:"volume_ids"`
		Permanent bool     `json:"delete_permanently"`
	}](r)
	if b.Action != "delete" || len(b.ID) != 1 {
		c.fault("a wrong action: %+v", b)
		refuseVerda(w, 400, "invalid_request")
		return
	}
	s := c.server(b.ID[0])
	switch {
	case s == nil:
		refuseVerda(w, 404, "not_found")
		return
	case s.status == "deleting" || !s.Gone.IsZero():
		w.WriteHeader(204)
		return
	}
	how := "move_to_trash"
	if slices.Contains(b.Volumes, s.disk.ID) && b.Permanent {
		how = "delete_permanently"
	}
	s.stop()
	s.status = "deleting"
	time.AfterFunc(verdaEndTime, func() {
		c.Lock()
		defer c.Unlock()
		if s.Gone.IsZero() {
			s.gone()
			s.disk.end(c, how)
		}
	})
	w.WriteHeader(202)
}

// signed checks the signature of a link as S3 does, and whether it is still valid. The controller signs the header instead, which is not checked.
func (c *Verda) signed(r *http.Request) bool {
	q := r.URL.Query()
	if !q.Has("X-Amz-Signature") {
		return strings.Contains(r.Header.Get("Authorization"), "Credential=bucket-key/")
	}
	at, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	life, _ := strconv.Atoi(q.Get("X-Amz-Expires"))
	if err != nil || life <= 0 || life > 7*24*3600 || time.Now().After(at.Add(time.Duration(life)*time.Second)) {
		return false
	}
	name := r.Method + " " + r.URL.RequestURI()
	if c.good[name] {
		return true
	}
	again := *r.URL
	again.Scheme, again.Host = "http", r.Host
	want := q.Get("X-Amz-Signature")
	for _, k := range []string{"X-Amz-Signature", "X-Amz-Date", "X-Amz-Credential", "X-Amz-Algorithm", "X-Amz-SignedHeaders"} {
		q.Del(k)
	}
	again.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(r.Context(), r.Method, again.String(), nil)
	if err != nil {
		return false
	}
	signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
	link, _, err := signer.PresignHTTP(context.Background(), aws.Credentials{AccessKeyID: "bucket-key", SecretAccessKey: "pretended"}, req, "UNSIGNED-PAYLOAD", "s3", "eu-north-3", at)
	c.good[name] = err == nil && strings.Contains(link, "X-Amz-Signature="+want)
	return c.good[name]
}

func (c *Verda) listObjects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(c.objects)), func(k string) bool {
		return !strings.HasPrefix(k, q.Get("prefix")) || k <= q.Get("continuation-token")
	})
	more := len(keys) > verdaPage
	if more {
		keys = keys[:verdaPage]
	}
	var b strings.Builder
	for _, k := range keys {
		b.WriteString("<Contents><Key>" + escape(k) + "</Key><LastModified>" + c.objects[k].written.UTC().Format(time.RFC3339) + "</LastModified></Contents>")
	}
	if more {
		b.WriteString("<NextContinuationToken>" + escape(keys[verdaPage-1]) + "</NextContinuationToken>")
	}
	respondXML(w, 200, fmt.Sprintf("<ListBucketResult><IsTruncated>%t</IsTruncated>%s</ListBucketResult>", more, b.String()))
}

func (c *Verda) object(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !c.signed(r) {
		c.fault("%s %s without a valid signature", r.Method, key)
		respondXML(w, 403, "<Error><Code>AccessDenied</Code><Message>pretended</Message></Error>")
		return
	}
	o, exists := c.objects[key]
	switch r.Method {
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		c.version++
		c.objects[key] = stored{object{b, fmt.Sprintf("%q", strconv.Itoa(c.version))}, time.Now()}
	case http.MethodDelete:
		delete(c.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodHead:
		if !exists {
			w.WriteHeader(http.StatusNotFound)
		}
	case http.MethodGet:
		switch {
		case !exists:
			respondXML(w, 404, "<Error><Code>NoSuchKey</Code><Message>pretended</Message></Error>")
		case r.Header.Get("If-None-Match") == o.etag:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("ETag", o.etag)
			_, _ = io.Copy(w, bytes.NewReader(o.body))
		}
	}
}

// VerdaSecret is accepted by the pretended Verda.
func (w *World) VerdaSecret() (id, secret string, err error) { return "client", "pretended", nil }

// VerdaBucket is a client for its bucket. The keys may fail, if that is not nil.
func (w *World) VerdaBucket(keys func() error) *s3.Client {
	return s3.New(s3.Options{
		HTTPClient: w.Client, Region: "eu-north-3", BaseEndpoint: aws.String(w.URL + "/verda/s3"), UsePathStyle: true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			if keys != nil {
				if err := keys(); err != nil {
					return aws.Credentials{}, err
				}
			}
			return aws.Credentials{AccessKeyID: "bucket-key", SecretAccessKey: "pretended"}, nil
		}),
	})
}

// ReadLinks returns the links of the mailbox.
func (s *Server) ReadLinks() (links map[string]string) {
	_ = json.Unmarshal([]byte(s.Links), &links)
	return links
}
