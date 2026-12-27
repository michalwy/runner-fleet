package pretend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	awsRoleID   = "AROAPRETENDED"
	awsRunTime  = 4 * time.Second  // from the request until EC2 says that the VM runs
	awsBootTime = 40 * time.Second // from the request until the agent runs
	awsEndTime  = 30 * time.Second // from the order until it is terminated
	awsRemember = time.Hour        // how long a terminated VM stays in the list
	awsNotice   = 2 * time.Minute
)

// AWS pretends to be EC2, S3, IAM, EventBridge Scheduler and the metadata service of each VM. The bucket is my-ci-mailbox, and every zone has
// a subnet and an image.
type AWS struct {
	// Boot is called in a goroutine of its own when a VM has started. The context ends when the VM is gone.
	Boot func(ctx context.Context, vm *Instance)
	// Full says that there is no capacity.
	Full func(zone, instanceType string, spot bool) bool
	// Prices says what a Spot VM costs in a zone, 0 if that is not known. Nil: the caller may not know it.
	Prices func(instanceType, zone string) float64
	// Silent is a region where EC2 does not answer.
	Silent string
	// Late is how long a new VM is missing in the list of a region. Asking for its id works at once.
	Late time.Duration

	state
	all     []*Instance // also those that are gone
	objects map[string]object
	plans   map[string]time.Time // the schedules
	version int
	last    int
	Faults  []string // what the caller did wrong
}

type object struct {
	body []byte
	etag string
}

// Instance is a VM.
type Instance struct {
	ID, Zone, Name string
	Type           string
	Spot           bool
	Created        time.Time
	Gone           time.Time
	Request        url.Values // that created it

	aws    *AWS
	status string
	why    string // the code of the reason
	tags   map[string]string
	notice time.Time // when it ends
	taken  bool
	stop   context.CancelFunc
}

// NewAWS returns a cloud without VMs.
func NewAWS() *AWS { return &AWS{objects: map[string]object{}, plans: map[string]time.Time{}} }

// VMs returns the names of those that exist, as zone/name.
func (c *AWS) VMs() (names []string) {
	c.Lock()
	defer c.Unlock()
	for _, i := range c.all {
		if i.Gone.IsZero() {
			names = append(names, i.Zone+"/"+i.Name)
		}
	}
	slices.Sort(names)
	return names
}

// All returns every VM that was ever created, in that order.
func (c *AWS) All() []*Instance {
	c.Lock()
	defer c.Unlock()
	return slices.Clone(c.all)
}

// Objects returns the names of everything in the bucket.
func (c *AWS) Objects() []string {
	c.Lock()
	defer c.Unlock()
	return slices.Sorted(maps.Keys(c.objects))
}

func respondXML(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func refuseXML(w http.ResponseWriter, status int, code string) {
	respondXML(w, status, "<Response><Errors><Error><Code>"+code+"</Code><Message>pretended</Message></Error></Errors><RequestID>1</RequestID></Response>")
}

// Handler serves the services below /aws/{service}/{region}.
func (c *AWS) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /aws/ec2/{region}", c.compute)
	mux.HandleFunc("POST /aws/iam/{region}", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("Action") != "GetInstanceProfile" || r.FormValue("InstanceProfileName") != "runner-fleet-vm" {
			respondXML(w, 404, "<ErrorResponse><Error><Type>Sender</Type><Code>NoSuchEntity</Code><Message>pretended</Message></Error></ErrorResponse>")
			return
		}
		respondXML(w, 200, "<GetInstanceProfileResponse><GetInstanceProfileResult><InstanceProfile><Roles><member><RoleId>"+awsRoleID+
			"</RoleId></member></Roles></InstanceProfile></GetInstanceProfileResult></GetInstanceProfileResponse>")
	})
	mux.HandleFunc("POST /aws/scheduler/{region}/schedules/{name}", c.plan)
	mux.HandleFunc("GET /aws/s3/{region}/my-ci-mailbox", c.listObjects)
	mux.HandleFunc("/aws/s3/{region}/my-ci-mailbox/{key...}", c.object)
	return mux
}

func (c *AWS) compute(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	region := r.PathValue("region")
	c.Lock()
	defer c.Unlock()
	if region == c.Silent {
		refuseXML(w, 503, "Unavailable")
		return
	}
	filters := map[string][]string{}
	for i := 1; r.Form.Has(fmt.Sprintf("Filter.%d.Name", i)); i++ {
		for j := 1; r.Form.Has(fmt.Sprintf("Filter.%d.Value.%d", i, j)); j++ {
			name := r.Form.Get(fmt.Sprintf("Filter.%d.Name", i))
			filters[name] = append(filters[name], r.Form.Get(fmt.Sprintf("Filter.%d.Value.%d", i, j)))
		}
	}
	switch action := r.Form.Get("Action"); action {
	case "DescribeImages":
		if !slices.Equal(filters["tag:runner-fleet-image"], []string{"runner-fleet"}) || r.Form.Get("Owner.1") != "self" {
			respondXML(w, 200, "<DescribeImagesResponse><imagesSet/></DescribeImagesResponse>")
			return
		}
		image := func(id, date string) string {
			return "<item><imageId>" + id + "</imageId><rootDeviceName>/dev/sda1</rootDeviceName><creationDate>" + date + "</creationDate></item>"
		}
		respondXML(w, 200, "<DescribeImagesResponse><imagesSet>"+image("ami-old", "2026-01-01T00:00:00.000Z")+image("ami-new", "2026-12-01T00:00:00.000Z")+
			image("ami-older", "2025-01-01T00:00:00.000Z")+"</imagesSet></DescribeImagesResponse>")
	case "DescribeSubnets":
		if !slices.Equal(filters["tag:Name"], []string{"ci"}) {
			respondXML(w, 200, "<DescribeSubnetsResponse><subnetSet/></DescribeSubnetsResponse>")
			return
		}
		respondXML(w, 200, "<DescribeSubnetsResponse><subnetSet><item><subnetId>subnet-"+filters["availability-zone"][0]+
			"</subnetId><vpcId>vpc-1</vpcId></item></subnetSet></DescribeSubnetsResponse>")
	case "DescribeSecurityGroups":
		respondXML(w, 200, "<DescribeSecurityGroupsResponse><securityGroupInfo><item><groupId>sg-1</groupId></item></securityGroupInfo></DescribeSecurityGroupsResponse>")
	case "RunInstances":
		c.run(w, r)
	case "DescribeInstances":
		var items strings.Builder
		for _, i := range c.all {
			ids := filters["instance-id"]
			switch {
			case regionOfZone(i.Zone) != region, ids != nil && !slices.Contains(ids, i.ID),
				ids == nil && time.Since(i.Created) < c.Late,
				!i.Gone.IsZero() && time.Since(i.Gone) > awsRemember:
				continue
			}
			if !slices.ContainsFunc(slices.Collect(maps.Keys(filters)), func(f string) bool {
				tag, ok := strings.CutPrefix(f, "tag:")
				return ok && !slices.Contains(filters[f], i.tags[tag])
			}) {
				items.WriteString("<item><instancesSet>" + i.xml() + "</instancesSet></item>")
			}
		}
		respondXML(w, 200, "<DescribeInstancesResponse><reservationSet>"+items.String()+"</reservationSet></DescribeInstancesResponse>")
	case "DescribeSpotPriceHistory":
		if c.Prices == nil {
			refuseXML(w, 403, "UnauthorizedOperation")
			return
		}
		// The price now is an hour old. It was twice as high ten days ago, and three times 60 days ago. Whoever asks for the past gets it on a second page.
		start, _ := time.Parse(time.RFC3339, r.Form.Get("StartTime"))
		changes, next := map[time.Duration]float64{time.Hour: 1}, ""
		if time.Since(start) > time.Hour {
			next = "<nextToken>more</nextToken>"
		}
		if r.Form.Get("NextToken") == "more" {
			changes, next = map[time.Duration]float64{10 * 24 * time.Hour: 2, 60 * 24 * time.Hour: 3}, ""
		}
		zones := map[string]bool{}
		for i := 1; r.Form.Has(fmt.Sprintf("Filter.1.Value.%d", i)); i++ {
			zones[r.Form.Get(fmt.Sprintf("Filter.1.Value.%d", i))] = r.Form.Get("Filter.1.Name") == "availability-zone"
		}
		var items strings.Builder
		for i := 1; r.Form.Has(fmt.Sprintf("InstanceType.%d", i)); i++ {
			for _, letter := range "abc" {
				kind, zone := r.Form.Get(fmt.Sprintf("InstanceType.%d", i)), region+string(letter)
				usd := c.Prices(kind, zone)
				for ago, times := range changes {
					if usd == 0 || !zones[zone] {
						continue
					}
					fmt.Fprintf(&items, "<item><instanceType>%s</instanceType><productDescription>%s</productDescription><spotPrice>%f</spotPrice><timestamp>%s</timestamp><availabilityZone>%s</availabilityZone></item>",
						kind, r.Form.Get("ProductDescription.1"), usd*times, time.Now().Add(-ago).UTC().Format(time.RFC3339), zone)
				}
			}
		}
		respondXML(w, 200, "<DescribeSpotPriceHistoryResponse><spotPriceHistorySet>"+items.String()+"</spotPriceHistorySet>"+next+"</DescribeSpotPriceHistoryResponse>")
	case "TerminateInstances":
		i := c.byID(r.Form.Get("InstanceId.1"))
		if i == nil || !i.Gone.IsZero() && time.Since(i.Gone) > awsRemember {
			refuseXML(w, 400, "InvalidInstanceID.NotFound")
			return
		}
		i.end(awsEndTime, "Client.UserInitiatedShutdown")
		respondXML(w, 200, "<TerminateInstancesResponse><instancesSet/></TerminateInstancesResponse>")
	default:
		refuseXML(w, 400, "InvalidAction")
	}
}

func regionOfZone(zone string) string { return zone[:len(zone)-1] }

func (c *AWS) byID(id string) *Instance {
	i := slices.IndexFunc(c.all, func(i *Instance) bool { return i.ID == id })
	if i < 0 {
		return nil
	}
	return c.all[i]
}

var minutes = regexp.MustCompile(`shutdown -P \+([0-9]+)`)

func (c *AWS) run(w http.ResponseWriter, r *http.Request) {
	token := r.Form.Get("ClientToken")
	if i := slices.IndexFunc(c.all, func(i *Instance) bool { return i.Request.Get("ClientToken") == token }); i >= 0 {
		respondXML(w, 200, "<RunInstancesResponse><instancesSet>"+c.all[i].xml()+"</instancesSet></RunInstancesResponse>")
		return
	}
	c.last++
	i := &Instance{
		ID: fmt.Sprintf("i-%08d", c.last), Zone: strings.TrimPrefix(r.Form.Get("NetworkInterface.1.SubnetId"), "subnet-"), Type: r.Form.Get("InstanceType"),
		Spot: r.Form.Get("InstanceMarketOptions.MarketType") == "spot", Created: time.Now(), Request: r.Form,
		aws: c, status: "pending", tags: map[string]string{},
	}
	for n := 1; r.Form.Has(fmt.Sprintf("TagSpecification.1.Tag.%d.Key", n)); n++ {
		i.tags[r.Form.Get(fmt.Sprintf("TagSpecification.1.Tag.%d.Key", n))] = r.Form.Get(fmt.Sprintf("TagSpecification.1.Tag.%d.Value", n))
	}
	i.Name = i.tags["Name"]
	if c.Full != nil && c.Full(i.Zone, i.Type, i.Spot) {
		if c.last%3 == 0 {
			refuseXML(w, 400, "VcpuLimitExceeded")
		} else {
			refuseXML(w, 500, "InsufficientInstanceCapacity")
		}
		return
	}
	c.all = append(c.all, i)
	ctx, stop := context.WithCancel(context.Background())
	i.stop = stop
	time.AfterFunc(awsRunTime, func() {
		c.Lock()
		defer c.Unlock()
		if i.status == "pending" {
			i.status = "running"
		}
	})
	after := func(d time.Duration, f func()) {
		timer := time.AfterFunc(d, f)
		context.AfterFunc(ctx, func() { timer.Stop() })
	}
	after(awsBootTime, func() {
		if c.Boot != nil && ctx.Err() == nil {
			c.Boot(ctx, i)
		}
	})
	script, _ := base64.StdEncoding.DecodeString(r.Form.Get("UserData"))
	if m := minutes.FindSubmatch(script); m != nil {
		n, _ := strconv.Atoi(string(m[1]))
		after(awsBootTime+time.Duration(n)*time.Minute, i.Shutdown)
	} else {
		c.Faults = append(c.Faults, i.Name+" does not plan its own end")
	}
	respondXML(w, 200, "<RunInstancesResponse><instancesSet>"+i.xml()+"</instancesSet></RunInstancesResponse>")
}

func (i *Instance) xml() string {
	var b strings.Builder
	el := func(name, value string) { b.WriteString("<" + name + ">" + escape(value) + "</" + name + ">") }
	b.WriteString("<item>")
	el("instanceId", i.ID)
	el("instanceType", i.Type)
	el("launchTime", i.Created.UTC().Format(time.RFC3339))
	b.WriteString("<instanceState><name>" + i.status + "</name></instanceState><placement><availabilityZone>" + i.Zone + "</availabilityZone></placement>")
	if i.Spot {
		el("instanceLifecycle", "spot")
	}
	if i.why != "" {
		b.WriteString("<stateReason><code>" + i.why + "</code><message>pretended</message></stateReason>")
		if !i.Gone.IsZero() {
			el("reason", "User initiated ("+i.Gone.UTC().Format("2006-01-02 15:04:05")+" GMT)")
		}
	}
	b.WriteString("<tagSet>")
	for _, k := range slices.Sorted(maps.Keys(i.tags)) {
		b.WriteString("<item><key>" + escape(k) + "</key><value>" + escape(i.tags[k]) + "</value></item>")
	}
	b.WriteString("</tagSet></item>")
	return b.String()
}

// end stops the VM now. It is terminated after a while. The lock must be held.
func (i *Instance) end(after time.Duration, why string) {
	if i.status == "shutting-down" || i.status == "terminated" {
		return
	}
	i.status, i.why = "shutting-down", why
	i.stop()
	done := func() {
		i.status, i.Gone = "terminated", time.Now()
		i.aws.change()
	}
	if after == 0 {
		done()
		return
	}
	time.AfterFunc(after, func() {
		i.aws.Lock()
		defer i.aws.Unlock()
		done()
	})
	i.aws.change()
}

// Shutdown is what the VM does when a program on it calls poweroff.
func (i *Instance) Shutdown() {
	i.aws.Lock()
	defer i.aws.Unlock()
	i.end(awsEndTime, "Client.InstanceInitiatedShutdown")
}

// Vanish takes the VM back without a word.
func (i *Instance) Vanish() {
	i.aws.Lock()
	defer i.aws.Unlock()
	i.end(0, "Server.SpotInstanceTermination")
}

// Preempt takes a Spot VM back: a notice, and the end two minutes later.
func (i *Instance) Preempt() {
	i.aws.Lock()
	defer i.aws.Unlock()
	if i.taken || i.status != "running" && i.status != "pending" {
		return
	}
	i.taken, i.notice = true, time.Now().Add(awsNotice)
	time.AfterFunc(awsNotice, i.Vanish)
}

func (c *AWS) plan(w http.ResponseWriter, r *http.Request) {
	body := read[struct {
		ScheduleExpression, ActionAfterCompletion string
		Target                                    struct{ Arn, Input, RoleArn string }
	}](r)
	c.Lock()
	defer c.Unlock()
	name := r.PathValue("name")
	at, err := time.Parse("at(2006-01-02T15:04:05)", body.ScheduleExpression)
	var input struct {
		IDs []string `json:"InstanceIds"`
	}
	_ = json.Unmarshal([]byte(body.Target.Input), &input)
	if err != nil || body.Target.Arn != "arn:aws:scheduler:::aws-sdk:ec2:terminateInstances" || len(input.IDs) != 1 || body.ActionAfterCompletion != "DELETE" {
		w.Header().Set("X-Amzn-Errortype", "ValidationException")
		respond(w, 400, map[string]any{"Message": "pretended"})
		return
	}
	if _, exists := c.plans[name]; exists {
		w.Header().Set("X-Amzn-Errortype", "ConflictException")
		respond(w, 409, map[string]any{"Message": "pretended"})
		return
	}
	c.plans[name] = at
	if i := c.byID(input.IDs[0]); i != nil {
		ctx, stop := context.WithCancel(context.Background())
		was := i.stop
		i.stop = func() { was(); stop() }
		timer := time.AfterFunc(time.Until(at), func() {
			c.Lock()
			defer c.Unlock()
			i.end(awsEndTime, "Client.UserInitiatedShutdown")
		})
		context.AfterFunc(ctx, func() { timer.Stop() })
	}
	respond(w, 200, map[string]any{"ScheduleArn": "arn:aws:scheduler:pretended"})
}

func (c *AWS) listObjects(w http.ResponseWriter, r *http.Request) {
	c.Lock()
	defer c.Unlock()
	if vmOfKey(r) != "" {
		respondXML(w, 403, "<Error><Code>AccessDenied</Code><Message>pretended</Message></Error>")
		return
	}
	q := r.URL.Query()
	keys := slices.DeleteFunc(slices.Sorted(maps.Keys(c.objects)), func(k string) bool {
		return !strings.HasPrefix(k, q.Get("prefix")) || k <= q.Get("continuation-token")
	})
	more := len(keys) > 3 // on each page
	if more {
		keys = keys[:3]
	}
	var b strings.Builder
	for _, k := range keys {
		b.WriteString("<Contents><Key>" + escape(k) + "</Key></Contents>")
	}
	if more {
		b.WriteString("<NextContinuationToken>" + escape(keys[2]) + "</NextContinuationToken>")
	}
	respondXML(w, 200, fmt.Sprintf("<ListBucketResult><IsTruncated>%t</IsTruncated>%s</ListBucketResult>", more, b.String()))
}

var signedBy = regexp.MustCompile(`Credential=VM-(i-[0-9]+)/`)

// vmOfKey says which VM a request comes from, or nothing if it is the controller.
func vmOfKey(r *http.Request) string {
	if m := signedBy.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		return m[1]
	}
	return ""
}

func (c *AWS) object(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	c.Lock()
	defer c.Unlock()
	if vm := vmOfKey(r); vm != "" { // what the policy of the role allows
		own := "example/mail/" + awsRoleID + ":" + vm + "/"
		allowed := map[string]string{own + "orders.json": http.MethodGet, own + "report.json": http.MethodPut}
		if allowed[key] != r.Method {
			c.Faults = append(c.Faults, fmt.Sprintf("%s: %s %s is not allowed", vm, r.Method, key))
			respondXML(w, 403, "<Error><Code>AccessDenied</Code><Message>pretended</Message></Error>")
			return
		}
	}
	o, exists := c.objects[key]
	switch r.Method {
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		c.version++
		c.objects[key] = object{b, fmt.Sprintf("%q", strconv.Itoa(c.version))}
	case http.MethodDelete:
		delete(c.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		switch {
		case !exists:
			respondXML(w, 404, "<Error><Code>NoSuchKey</Code><Message>pretended</Message></Error>")
		case r.Header.Get("If-None-Match") == o.etag:
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("ETag", o.etag)
			_, _ = w.Write(o.body)
		}
	}
}

// Client is a client on this VM: it reaches the VM's own metadata service at the usual address.
func (i *Instance) Client(w *World) *http.Client { return &http.Client{Transport: onVM{i, w}} }

type onVM struct {
	vm    *Instance
	world *World
}

func (o onVM) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "169.254.169.254" {
		to, err := url.Parse(o.world.URL + "/aws-metadata/" + o.vm.ID + r.URL.Path)
		if err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		r.URL, r.Host = to, to.Host
	}
	return o.world.Client.Transport.RoundTrip(r)
}

// Metadata serves the metadata service of each VM, in its second version only.
func (c *AWS) Metadata() http.Handler {
	mux := http.NewServeMux()
	const root = "/aws-metadata/{id}/latest"
	mux.HandleFunc("PUT "+root+"/api/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
		_, _ = io.WriteString(w, "token")
	})
	mux.HandleFunc("GET "+root+"/meta-data/{path...}", func(w http.ResponseWriter, r *http.Request) {
		c.Lock()
		defer c.Unlock()
		i := c.byID(r.PathValue("id"))
		if r.Header.Get("X-Aws-Ec2-Metadata-Token") != "token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path := strings.TrimSuffix(r.PathValue("path"), "/")
		tag, isTag := strings.CutPrefix(path, "tags/instance/")
		switch {
		case isTag && i.tags[tag] != "":
			_, _ = io.WriteString(w, i.tags[tag])
		case path == "instance-id":
			_, _ = io.WriteString(w, i.ID)
		case path == "iam/security-credentials":
			_, _ = io.WriteString(w, "runner-fleet-vm")
		case path == "iam/security-credentials/runner-fleet-vm":
			respond(w, 200, map[string]any{
				"Code": "Success", "AccessKeyId": "VM-" + i.ID, "SecretAccessKey": "pretended", "Token": "pretended", "Expiration": time.Now().Add(6 * time.Hour).UTC(),
			})
		case path == "spot/instance-action" && !i.notice.IsZero():
			respond(w, 200, map[string]any{"action": "terminate", "time": i.notice.UTC().Format(time.RFC3339)})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return mux
}
