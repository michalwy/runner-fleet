// Package aws creates VMs at AWS EC2. What Google's VMs bring along comes from other services here: S3 is the mailbox and remembers the VMs that
// are gone, and EventBridge Scheduler ends a VM after its maximum run time. See section 6a of the design.
package aws

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/scheduler"
	schedule "github.com/aws/aws-sdk-go-v2/service/scheduler/types"
	"github.com/aws/smithy-go"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

const (
	tagName    = "Name"
	tagFleet   = "runner-fleet"
	tagProfile = "runner-fleet-profile"
	tagVariant = "runner-fleet-variant"
	// tagImage marks the images that build.sh made. Its value is the name in the configuration.
	tagImage = "runner-fleet-image"
	// TagMailbox tells the agent where its mailbox is.
	TagMailbox = "runner-fleet-mailbox"

	// OrdersKey is what the controller writes into the mailbox of a VM.
	OrdersKey = "orders.json"
	// ReportKey is what the agent writes into it.
	ReportKey = "report.json"

	// pollEvery is how often Create asks whether the VM runs.
	pollEvery = 2 * time.Second
	// lag is how long EC2's list may lack a new VM.
	lag = 2 * time.Minute
	// kept is how far back the memory in the bucket is used. Its lifecycle rule must not delete anything earlier.
	kept = 7 * 24 * time.Hour
	// notice is how long before its end a Spot VM knows it. A job that failed since then was probably lost.
	notice = 2 * time.Minute
	// stamp is a time in the name of an object.
	stamp = "20060102T150405Z"
)

// Settings say where the VMs are created. The names of the subnet, the security group and the image are the same in every region.
type Settings struct {
	Fleet           string
	Bucket          string
	BucketRegion    string
	Subnet          string // its tag Name; one in every zone
	SecurityGroup   string // its name in the network of the subnet
	Image           string
	InstanceProfile string // the name; it has the role of the VMs
	ScheduleRole    string // the ARN of the role that ends VMs
	DiskGB          int
	Zones           []string // where the fleet creates VMs
}

// Endpoint returns the address of a service, or nothing for the real one.
type Endpoint func(service, region string) string

// AWS is a cloud.Provider.
type AWS struct {
	settings  Settings
	ec2       map[string]*ec2.Client // by region
	schedules map[string]*scheduler.Client
	s3        *s3.Client
	iam       *iam.Client
	keys      sdk.CredentialsProvider

	mu    sync.Mutex
	role  string            // the id of the role of the VMs
	vms   map[string]*known // by name
	noted map[string]bool   // objects that exist, so that they are not written again
}

// known is a VM that this provider has created or listed.
type known struct {
	id, region string
	ready      time.Time // when Create was done with it; zero if it is not, or if an earlier controller created it
}

var (
	_ cloud.Provider = (*AWS)(nil)
	_ cloud.Pricer   = (*AWS)(nil)
)

// New returns the provider. The endpoints are nil except in tests.
func New(s Settings, c sdk.Config, at Endpoint) *AWS {
	a := &AWS{
		settings: s, keys: c.Credentials, ec2: map[string]*ec2.Client{}, schedules: map[string]*scheduler.Client{},
		s3:  Bucket(c, s.BucketRegion, at),
		iam: iam.NewFromConfig(c, func(o *iam.Options) { o.Region, o.BaseEndpoint = s.BucketRegion, at.of("iam", s.BucketRegion) }),
		vms: map[string]*known{}, noted: map[string]bool{},
	}
	for _, zone := range s.Zones {
		region := regionOf(zone)
		a.ec2[region] = ec2.NewFromConfig(c, func(o *ec2.Options) { o.Region, o.BaseEndpoint = region, at.of("ec2", region) })
		a.schedules[region] = scheduler.NewFromConfig(c, func(o *scheduler.Options) {
			o.Region, o.BaseEndpoint = region, at.of("scheduler", region)
		})
	}
	return a
}

func (e Endpoint) of(service, region string) *string {
	if e == nil {
		return nil
	}
	return new(e(service, region))
}

// Bucket returns a client for the mailboxes. The agent uses it too.
func Bucket(c sdk.Config, region string, at Endpoint) *s3.Client {
	return s3.NewFromConfig(c, func(o *s3.Options) {
		o.Region, o.BaseEndpoint, o.UsePathStyle = region, at.of("s3", region), at != nil
		o.RequestChecksumCalculation = sdk.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = sdk.ResponseChecksumValidationWhenRequired
	})
}

// regionOf cuts the letter off a zone like eu-central-1a.
func regionOf(zone string) string { return zone[:len(zone)-1] }

// noCapacity are the codes of EC2 that mean: not now, not here or not for you. Another candidate may work.
var noCapacity = []string{
	"InsufficientInstanceCapacity", "InsufficientCapacity", "UnfulfillableCapacity", "SpotMaxPriceTooLow", // no room
	"MaxSpotInstanceCountExceeded", "InstanceLimitExceeded", "VcpuLimitExceeded", "VolumeLimitExceeded", // a quota
	"InsufficientFreeAddressesInSubnet", // no room in the network
	"Unsupported",                       // the zone does not have this type
}

func code(err error) string {
	var e smithy.APIError
	if errors.As(err, &e) {
		return e.ErrorCode()
	}
	return ""
}

func explain(err error) error {
	switch c := code(err); {
	case slices.Contains(noCapacity, c):
		return fmt.Errorf("%w: %w", cloud.ErrNoCapacity, err)
	case c == "UnauthorizedOperation" || c == "AccessDenied" || c == "AccessDeniedException":
		return fmt.Errorf("%w: %w", cloud.ErrForbidden, err)
	}
	return err
}

func filter(name string, values ...string) types.Filter {
	return types.Filter{Name: &name, Values: values}
}

// place is what a new VM needs from its region, found by name.
type place struct {
	image, root   string // root is the name of its first disk
	subnet, group string
}

func (a *AWS) place(ctx context.Context, zone string) (p place, err error) {
	at := a.ec2[regionOf(zone)]
	images, err := at.DescribeImages(ctx, &ec2.DescribeImagesInput{
		Owners:  []string{"self"},
		Filters: []types.Filter{filter("tag:"+tagImage, a.settings.Image), filter("state", "available"), filter("architecture", "x86_64")},
	})
	if err != nil {
		return p, fmt.Errorf("image: %w", err)
	}
	if len(images.Images) == 0 {
		return p, fmt.Errorf("no image in %s has the tag %s=%s", regionOf(zone), tagImage, a.settings.Image)
	}
	// The dates are all in the same form, so the greatest text is the newest one.
	newest := slices.MaxFunc(images.Images, func(a, b types.Image) int {
		return cmp.Compare(sdk.ToString(a.CreationDate), sdk.ToString(b.CreationDate))
	})
	p.image, p.root = sdk.ToString(newest.ImageId), sdk.ToString(newest.RootDeviceName)

	subnets, err := at.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{
		Filters: []types.Filter{filter("tag:"+tagName, a.settings.Subnet), filter("availability-zone", zone)},
	})
	if err != nil {
		return p, fmt.Errorf("subnet: %w", err)
	}
	if len(subnets.Subnets) != 1 {
		return p, fmt.Errorf("%d subnets in %s have the name %q, need one", len(subnets.Subnets), zone, a.settings.Subnet)
	}
	p.subnet = sdk.ToString(subnets.Subnets[0].SubnetId)
	groups, err := at.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{
		Filters: []types.Filter{filter("group-name", a.settings.SecurityGroup), filter("vpc-id", sdk.ToString(subnets.Subnets[0].VpcId))},
	})
	if err != nil {
		return p, fmt.Errorf("security group: %w", err)
	}
	if len(groups.SecurityGroups) != 1 {
		return p, fmt.Errorf("the network of the subnet in %s has no security group %q", zone, a.settings.SecurityGroup)
	}
	p.group = sdk.ToString(groups.SecurityGroups[0].GroupId)
	return p, nil
}

// roleID asks once for the id of the role of the VMs. The names of the mailboxes begin with it, because that is how the role can be limited to
// the mailbox of its own VM.
func (a *AWS) roleID(ctx context.Context) (string, error) {
	a.mu.Lock()
	id := a.role
	a.mu.Unlock()
	if id != "" {
		return id, nil
	}
	reply, err := a.iam.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{InstanceProfileName: &a.settings.InstanceProfile})
	if err != nil {
		return "", fmt.Errorf("instance profile %s: %w", a.settings.InstanceProfile, explain(err))
	}
	if len(reply.InstanceProfile.Roles) != 1 {
		return "", fmt.Errorf("the instance profile %s has no role", a.settings.InstanceProfile)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.role = sdk.ToString(reply.InstanceProfile.Roles[0].RoleId)
	return a.role, nil
}

// Create returns when the VM runs, when AWS has the order to end it after its maximum run time, and when its mailbox has its first orders, in
// this order. So a VM without orders is one that an earlier controller did not finish.
func (a *AWS) Create(ctx context.Context, spec cloud.Spec) error {
	if err := a.create(ctx, spec); err != nil {
		return fmt.Errorf("create %s: %w", spec.Name, explain(err))
	}
	return nil
}

func (a *AWS) create(ctx context.Context, spec cloud.Spec) error {
	m := spec.Machine
	region := regionOf(m.Zone)
	role, err := a.roleID(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", cloud.ErrNotCreated, err)
	}
	p, err := a.place(ctx, m.Zone)
	if err != nil {
		return fmt.Errorf("%w: %w", cloud.ErrNotCreated, err)
	}
	if _, err := a.keys.Retrieve(ctx); err != nil { // both may have been known already
		return fmt.Errorf("%w: %w", cloud.ErrNotCreated, err)
	}
	tags := []types.Tag{
		{Key: new(tagName), Value: &spec.Name}, {Key: new(tagFleet), Value: &a.settings.Fleet}, {Key: new(tagProfile), Value: &spec.Profile},
		{Key: new(TagMailbox), Value: new(Mailbox{a.settings.BucketRegion, a.settings.Bucket, a.settings.Fleet + "/mail/" + role}.String())},
	}
	if spec.Variant != "" {
		tags = append(tags, types.Tag{Key: new(tagVariant), Value: &spec.Variant})
	}
	// The second line of defence, if the schedule fails: the VM ends itself, and an end from within deletes it too.
	minutes := int(spec.MaxRunTime.Minutes()) + 1
	script := fmt.Sprintf("#!/bin/sh\nshutdown -P +%d\n", minutes)
	in := &ec2.RunInstancesInput{
		ClientToken: &spec.Name, MinCount: new(int32(1)), MaxCount: new(int32(1)),
		ImageId: &p.image, InstanceType: types.InstanceType(m.Type),
		UserData:                          new(base64.StdEncoding.EncodeToString([]byte(script))),
		InstanceInitiatedShutdownBehavior: types.ShutdownBehaviorTerminate,
		IamInstanceProfile:                &types.IamInstanceProfileSpecification{Name: &a.settings.InstanceProfile},
		MetadataOptions: &types.InstanceMetadataOptionsRequest{
			HttpEndpoint: types.InstanceMetadataEndpointStateEnabled, HttpTokens: types.HttpTokensStateRequired,
			HttpPutResponseHopLimit: new(int32(1)), InstanceMetadataTags: types.InstanceMetadataTagsStateEnabled,
		},
		NetworkInterfaces: []types.InstanceNetworkInterfaceSpecification{{
			DeviceIndex: new(int32(0)), SubnetId: &p.subnet, Groups: []string{p.group}, AssociatePublicIpAddress: new(true), DeleteOnTermination: new(true),
		}},
		BlockDeviceMappings: []types.BlockDeviceMapping{{
			DeviceName: &p.root,
			Ebs: &types.EbsBlockDevice{
				VolumeSize: new(int32(a.settings.DiskGB)), VolumeType: types.VolumeType(m.DiskType), DeleteOnTermination: new(true),
			},
		}},
		TagSpecifications: []types.TagSpecification{
			{ResourceType: types.ResourceTypeInstance, Tags: tags}, {ResourceType: types.ResourceTypeVolume, Tags: tags},
		},
	}
	if m.Spot {
		in.InstanceMarketOptions = &types.InstanceMarketOptionsRequest{
			MarketType: types.MarketTypeSpot,
			SpotOptions: &types.SpotMarketOptions{
				SpotInstanceType: types.SpotInstanceTypeOneTime, InstanceInterruptionBehavior: types.InstanceInterruptionBehaviorTerminate,
			},
		}
	}
	reply, err := a.ec2[region].RunInstances(ctx, in)
	if err != nil {
		return err
	}
	vm := &known{id: sdk.ToString(reply.Instances[0].InstanceId), region: region}
	a.mu.Lock()
	a.vms[spec.Name] = vm
	a.mu.Unlock()
	if err := a.plan(ctx, vm, spec); err != nil {
		return fmt.Errorf("schedule of its end: %w", err)
	}
	if err := a.write(ctx, a.settings.Fleet+"/mail/"+role+":"+vm.id+"/"+OrdersKey, spec.Orders); err != nil {
		return fmt.Errorf("first orders: %w", err)
	}
	if err := a.started(ctx, vm); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	vm.ready = time.Now()
	return nil
}

// plan lets AWS itself end the VM after its maximum run time. The schedule deletes itself afterwards, also if the VM is gone already.
func (a *AWS) plan(ctx context.Context, vm *known, spec cloud.Spec) error {
	input, err := json.Marshal(map[string][]string{"InstanceIds": {vm.id}})
	if err != nil {
		return err
	}
	_, err = a.schedules[vm.region].CreateSchedule(ctx, &scheduler.CreateScheduleInput{
		Name: &spec.Name, ClientToken: &spec.Name,
		ScheduleExpression:    new("at(" + time.Now().UTC().Add(spec.MaxRunTime).Format("2006-01-02T15:04:05") + ")"),
		FlexibleTimeWindow:    &schedule.FlexibleTimeWindow{Mode: schedule.FlexibleTimeWindowModeOff},
		ActionAfterCompletion: schedule.ActionAfterCompletionDelete,
		Target: &schedule.Target{
			Arn: new("arn:aws:scheduler:::aws-sdk:ec2:terminateInstances"), RoleArn: &a.settings.ScheduleRole, Input: new(string(input)),
		},
	})
	if code(err) == "ConflictException" {
		return nil // an attempt whose answer was lost
	}
	return err
}

// started waits until a VM runs.
func (a *AWS) started(ctx context.Context, vm *known) error {
	for {
		reply, err := a.ec2[vm.region].DescribeInstances(ctx, &ec2.DescribeInstancesInput{Filters: []types.Filter{filter("instance-id", vm.id)}})
		if err != nil {
			return err
		}
		for _, r := range reply.Reservations {
			for _, i := range r.Instances {
				switch state(i) {
				case types.InstanceStateNameRunning:
					return nil
				case types.InstanceStateNamePending:
				default:
					why := sdk.ToString(reason(i).Code) + ": " + sdk.ToString(reason(i).Message)
					if _, short, _ := strings.Cut(sdk.ToString(reason(i).Code), "."); slices.Contains(noCapacity, short) {
						return fmt.Errorf("%w: %s", cloud.ErrNoCapacity, why)
					}
					return errors.New("it ended at once: " + why)
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

func state(i types.Instance) types.InstanceStateName {
	if i.State == nil {
		return ""
	}
	return i.State.Name
}

func reason(i types.Instance) types.StateReason {
	if i.StateReason == nil {
		return types.StateReason{}
	}
	return *i.StateReason
}

func tag(i types.Instance, key string) string {
	for _, t := range i.Tags {
		if sdk.ToString(t.Key) == key {
			return sdk.ToString(t.Value)
		}
	}
	return ""
}

// instances lists those of a region with the tag of the fleet that pass a filter, also those that ended a short time ago.
func (a *AWS) instances(ctx context.Context, region string, more ...types.Filter) (all []types.Instance, err error) {
	pages := ec2.NewDescribeInstancesPaginator(a.ec2[region], &ec2.DescribeInstancesInput{
		Filters: append(more, filter("tag:"+tagFleet, a.settings.Fleet)),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", region, explain(err))
		}
		for _, r := range page.Reservations {
			all = append(all, r.Instances...)
		}
	}
	return all, nil
}

// find returns the id of a VM, or nil if there is none.
func (a *AWS) find(ctx context.Context, vm cloud.Ref) (*known, error) {
	a.mu.Lock()
	k := a.vms[vm.Name]
	a.mu.Unlock()
	if k != nil {
		return k, nil
	}
	region := regionOf(vm.Zone)
	some, err := a.instances(ctx, region, filter("tag:"+tagName, vm.Name))
	if err != nil {
		return nil, err
	}
	for _, i := range some {
		if state(i) != types.InstanceStateNameTerminated {
			return &known{id: sdk.ToString(i.InstanceId), region: region}, nil
		}
	}
	return nil, nil
}

// Delete starts the deletion of a VM.
func (a *AWS) Delete(ctx context.Context, vm cloud.Ref) error {
	k, err := a.find(ctx, vm)
	if err == nil && k != nil {
		_, err = a.ec2[k.region].TerminateInstances(ctx, &ec2.TerminateInstancesInput{InstanceIds: []string{k.id}})
	}
	if err != nil && code(err) != "InvalidInstanceID.NotFound" {
		return fmt.Errorf("delete %s: %w", vm, explain(err))
	}
	return nil
}

// List asks every region of the fleet. It also writes down which VMs it sees and which have ended, because EC2 forgets those after an hour.
func (a *AWS) List(ctx context.Context) ([]cloud.VM, error) {
	began := time.Now()
	role, err := a.roleID(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	var vms []cloud.VM
	seen := map[string]bool{}
	for _, region := range slices.Sorted(maps.Keys(a.ec2)) {
		some, err := a.instances(ctx, region)
		if err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		for _, i := range some {
			name, mail := tag(i, tagName), a.settings.Fleet+"/mail/"+role+":"+sdk.ToString(i.InstanceId)+"/"
			if err := a.remember(ctx, name, mail, i); err != nil {
				return nil, fmt.Errorf("list: %s: %w", name, explain(err))
			}
			if state(i) == types.InstanceStateNameTerminated {
				a.mu.Lock()
				delete(a.vms, name)
				a.mu.Unlock()
				continue
			}
			seen[name] = true
			vm, err := a.toVM(ctx, name, mail, i)
			if err != nil {
				return nil, fmt.Errorf("list: %s: %w", name, explain(err))
			}
			vms = append(vms, vm)
			a.mu.Lock()
			if a.vms[name] == nil {
				a.vms[name] = &known{id: sdk.ToString(i.InstanceId), region: region}
			}
			a.mu.Unlock()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for name, k := range a.vms {
		if seen[name] || k.ready.IsZero() || k.ready.After(began) {
			continue
		}
		if began.Sub(k.ready) < lag {
			return nil, fmt.Errorf("list: the new VM %s is missing in it", name)
		}
		delete(a.vms, name)
	}
	return vms, nil
}

func (a *AWS) toVM(ctx context.Context, name, mail string, i types.Instance) (cloud.VM, error) {
	vm := cloud.VM{
		Ref: cloud.Ref{Name: name}, Profile: tag(i, tagProfile), Variant: tag(i, tagVariant),
		Type: string(i.InstanceType), Spot: i.InstanceLifecycle == types.InstanceLifecycleTypeSpot, Created: sdk.ToTime(i.LaunchTime),
	}
	if i.Placement != nil {
		vm.Zone = sdk.ToString(i.Placement.AvailabilityZone)
	}
	if s := state(i); s != types.InstanceStateNamePending && s != types.InstanceStateNameRunning {
		vm.Stopped = true
	}
	found, err := a.read(ctx, mail+OrdersKey, &vm.Orders)
	if !found {
		vm.Stopped = true // its creation was never finished
	}
	return vm, err
}

// remember writes down when a VM began and ended. The times are in the names of empty objects, so one list tells everything.
func (a *AWS) remember(ctx context.Context, name, mail string, i types.Instance) error {
	if err := a.note(ctx, name, "from", sdk.ToTime(i.LaunchTime)); err != nil || state(i) != types.InstanceStateNameTerminated {
		return err
	}
	id := sdk.ToString(i.InstanceId)
	a.mu.Lock()
	known := a.noted[id]
	a.mu.Unlock()
	if known {
		return nil
	}
	end := ended(sdk.ToString(i.StateTransitionReason))
	if c := sdk.ToString(reason(i).Code); c == "Server.SpotInstanceTermination" || c == "Server.SpotInstanceShutdown" {
		if err := a.take(ctx, name, end.Add(-notice)); err != nil {
			return err
		}
	}
	if err := a.note(ctx, name, "until", end); err != nil {
		return err
	}
	// The configurations of its runners are of no use any more.
	if _, err := a.s3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &a.settings.Bucket, Key: new(mail + OrdersKey)}); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.noted[id] = true
	return nil
}

// take writes down once that AWS takes a VM back.
func (a *AWS) take(ctx context.Context, name string, at time.Time) error {
	key := "taken/" + name
	a.mu.Lock()
	known := a.noted[key]
	a.mu.Unlock()
	if known {
		return nil
	}
	if err := a.note(ctx, name, "taken", at); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.noted[key] = true
	return nil
}

// ended reads the time from a text like "User initiated (2026-12-26 19:30:00 GMT)". Without one it is now.
func ended(text string) time.Time {
	if _, at, ok := strings.Cut(text, "("); ok {
		if t, err := time.Parse("2006-01-02 15:04:05 MST", strings.TrimSuffix(at, ")")); err == nil {
			return t
		}
	}
	return time.Now()
}

func (a *AWS) lives() string { return a.settings.Fleet + "/lives/" }

func (a *AWS) note(ctx context.Context, name, what string, at time.Time) error {
	key := a.lives() + name + "/" + what + "-" + at.UTC().Format(stamp)
	a.mu.Lock()
	known := a.noted[key]
	a.mu.Unlock()
	if known {
		return nil
	}
	if _, err := a.s3.PutObject(ctx, &s3.PutObjectInput{Bucket: &a.settings.Bucket, Key: &key, Body: bytes.NewReader(nil)}); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.noted[key] = true
	return nil
}

// notes calls f for everything that was written down.
func (a *AWS) notes(ctx context.Context, f func(vm, what string, at time.Time)) error {
	pages := s3.NewListObjectsV2Paginator(a.s3, &s3.ListObjectsV2Input{Bucket: &a.settings.Bucket, Prefix: new(a.lives())})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list the VMs of the past: %w", explain(err))
		}
		for _, o := range page.Contents {
			vm, note, _ := strings.Cut(strings.TrimPrefix(sdk.ToString(o.Key), a.lives()), "/")
			what, text, _ := strings.Cut(note, "-")
			if at, err := time.Parse(stamp, text); err == nil {
				f(vm, what, at)
			}
		}
	}
	return nil
}

// Taken reads what List and Report have written down.
func (a *AWS) Taken(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	taken := map[string]time.Time{}
	err := a.notes(ctx, func(vm, what string, at time.Time) {
		if before, ok := taken[vm]; what == "taken" && !at.Before(since) && (!ok || at.Before(before)) {
			taken[vm] = at // every controller that saw it has written its own time
		}
	})
	return taken, err
}

// Lives reads what List has written down. A VM that ended long before the next List has no end.
func (a *AWS) Lives(ctx context.Context) (map[string]cloud.Life, time.Time, error) {
	since := time.Now().Add(-kept)
	lives := map[string]cloud.Life{}
	err := a.notes(ctx, func(vm, what string, at time.Time) {
		life := lives[vm]
		switch {
		case what == "from":
			life.From = at
		case what == "until" && (life.Until.IsZero() || at.Before(life.Until)): // without a time from EC2 a later controller writes a later one
			life.Until = at
		}
		lives[vm] = life
	})
	maps.DeleteFunc(lives, func(_ string, l cloud.Life) bool { return l.From.Before(since) })
	return lives, since, err
}

func (a *AWS) write(ctx context.Context, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = a.s3.PutObject(ctx, &s3.PutObjectInput{Bucket: &a.settings.Bucket, Key: &key, Body: bytes.NewReader(b)})
	return err
}

func (a *AWS) read(ctx context.Context, key string, v any) (found bool, err error) {
	reply, err := a.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: &a.settings.Bucket, Key: &key})
	if code(err) == "NoSuchKey" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer reply.Body.Close()
	b, err := io.ReadAll(reply.Body)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

// mail returns the beginning of the names in the mailbox of a VM.
func (a *AWS) mail(ctx context.Context, vm cloud.Ref) (string, error) {
	role, err := a.roleID(ctx)
	if err != nil {
		return "", err
	}
	k, err := a.find(ctx, vm)
	if err != nil {
		return "", err
	}
	if k == nil {
		return "", cloud.ErrNotFound
	}
	return a.settings.Fleet + "/mail/" + role + ":" + k.id + "/", nil
}

// Send replaces the orders.
func (a *AWS) Send(ctx context.Context, vm cloud.Ref, orders cloud.Orders) error {
	mail, err := a.mail(ctx, vm)
	if err == nil {
		err = a.write(ctx, mail+OrdersKey, orders)
	}
	if err != nil {
		return fmt.Errorf("orders for %s: %w", vm, explain(err))
	}
	return nil
}

// Report reads what the agent wrote last.
func (a *AWS) Report(ctx context.Context, vm cloud.Ref) (*cloud.Report, error) {
	mail, err := a.mail(ctx, vm)
	if errors.Is(err, cloud.ErrNotFound) {
		return nil, nil // the list says it too
	}
	var r cloud.Report
	found := false
	if err == nil {
		found, err = a.read(ctx, mail+ReportKey, &r)
	}
	if err != nil {
		return nil, fmt.Errorf("report of %s: %w", vm, explain(err))
	}
	if !found {
		return nil, nil
	}
	if r.Preempted {
		// The controller deletes such a VM as soon as it is empty, and then EC2 does not say any more that it was taken.
		if err := a.take(ctx, vm.Name, time.Now()); err != nil {
			return nil, fmt.Errorf("report of %s: %w", vm, explain(err))
		}
	}
	return &r, nil
}

// Mailbox says where the mailboxes of a fleet are. The agent adds the id of its VM.
type Mailbox struct{ Region, Bucket, Prefix string }

func (m Mailbox) String() string { return m.Region + "/" + m.Bucket + "/" + m.Prefix }

// ParseMailbox reads the tag of a VM.
func ParseMailbox(text string) (Mailbox, error) {
	p := strings.SplitN(text, "/", 3)
	if len(p) != 3 {
		return Mailbox{}, fmt.Errorf("%q is not a mailbox", text)
	}
	return Mailbox{p[0], p[1], p[2]}, nil
}

// Key returns the name of an object in the mailbox of one VM.
func (m Mailbox) Key(instance, object string) string { return m.Prefix + ":" + instance + "/" + object }

// NotModified tells whether S3 answered that an object is still the same.
func NotModified(err error) bool {
	var e interface{ HTTPStatusCode() int }
	return errors.As(err, &e) && e.HTTPStatusCode() == http.StatusNotModified
}
