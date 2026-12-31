// Package config reads the configuration file and checks all of it before anything is done.
package config

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/michalwy/runner-fleet/internal/policy"
)

// Config is the whole file. Secrets are not in it, only the paths of their files.
type Config struct {
	Fleet        string             `yaml:"fleet"`
	GitHub       GitHub             `yaml:"github"`
	Provider     Provider           `yaml:"provider"`
	Limits       Limits             `yaml:"limits"`
	Profiles     map[string]Profile `yaml:"profiles"`
	Repositories []Repository       `yaml:"repositories"`
	Choices      *Choices           `yaml:"choices"`   // nil: every profile uses its default variant
	Status       *Status            `yaml:"status"`    // nil: the controller listens nowhere
	History      *History           `yaml:"history"`   // nil: nothing is remembered for longer than a day
	Elsewhere    *Elsewhere         `yaml:"elsewhere"` // nil: jobs outside the fleet are not looked at
	Route        *Route             `yaml:"route"`     // nil: every job runs where its workflow says
}

// GitHub names the GitHub App that the controller acts as.
type GitHub struct {
	AppID          int64  `yaml:"app_id"`
	PrivateKeyFile string `yaml:"private_key_file"`
}

// Provider holds the settings of the cloud.
type Provider struct {
	Google *Google `yaml:"google"`
	AWS    *AWS    `yaml:"aws"`
	Verda  *Verda  `yaml:"verda"`
}

// CloudGoogle, CloudAWS and CloudVerda are the names of the clouds, as in the configuration.
const (
	CloudGoogle = "google"
	CloudAWS    = "aws"
	CloudVerda  = "verda"
)

// Names returns the clouds that are configured.
func (p Provider) Names() (names []string) {
	if p.Google != nil {
		names = append(names, CloudGoogle)
	}
	if p.AWS != nil {
		names = append(names, CloudAWS)
	}
	if p.Verda != nil {
		names = append(names, CloudVerda)
	}
	return names
}

// Google says where in Google Cloud the VMs are created.
type Google struct {
	Project string `yaml:"project"`
	Subnet  string `yaml:"subnet"` // the name; it must exist in the region of every candidate
	Image   string `yaml:"image"`  // projects/my-ci-project/global/images/family/runner-fleet
	DiskGB  int    `yaml:"disk_gb"`
	// ExtraPrice is what a VM costs besides its machine, such as its address and disk, in USD for each hour.
	ExtraPrice float64 `yaml:"extra_price"`
	// MaxVMs is the most VMs at once in this cloud. 0: only that of the limits counts.
	MaxVMs int `yaml:"max_vms"`
}

// AWS says where at AWS the VMs are created. The subnet, the security group and the image have the same names in every region.
type AWS struct {
	Bucket          string  `yaml:"bucket"` // private; it holds the mailboxes of the VMs
	BucketRegion    string  `yaml:"bucket_region"`
	Subnet          string  `yaml:"subnet"`           // its tag Name; one in the zone of every candidate
	SecurityGroup   string  `yaml:"security_group"`   // its name
	Image           string  `yaml:"image"`            // the value of the tag runner-fleet-image
	InstanceProfile string  `yaml:"instance_profile"` // the name; with the role of the VMs
	ScheduleRole    string  `yaml:"schedule_role"`    // the ARN of the role that ends VMs
	DiskGB          int     `yaml:"disk_gb"`
	ExtraPrice      float64 `yaml:"extra_price"` // as at Google
	MaxVMs          int     `yaml:"max_vms"`     // as at Google
}

// Verda says how the VMs at Verda are created. Verda has no mailbox for them, so that is in a bucket, there or at any other store that speaks S3.
type Verda struct {
	ClientIDFile     string `yaml:"client_id_file"`
	ClientSecretFile string `yaml:"client_secret_file"`
	Bucket           string `yaml:"bucket"` // private; it holds the mailboxes of the VMs, the sign of the guard and the bundle
	BucketEndpoint   string `yaml:"bucket_endpoint"`
	BucketRegion     string `yaml:"bucket_region"`
	AccessKeyFile    string `yaml:"access_key_file"`
	SecretKeyFile    string `yaml:"secret_key_file"`
	Image            string `yaml:"image"`  // one of Verda's own with Ubuntu 24.04
	Bundle           string `yaml:"bundle"` // the directory in the bucket with what a VM installs
	DiskGB           int    `yaml:"disk_gb"`
	// MinBalance is what must be left on the account, in its currency, for a new VM. 0: it is not looked at.
	MinBalance *float64 `yaml:"min_balance"`
	// GuardWithin is how long ago the guard may have run for a new VM. 0: no guard is needed.
	GuardWithin *Duration `yaml:"guard_within"`
	// SpotMinCommitment pays for 10 minutes of a Spot VM at least, in which Verda does not take it back.
	SpotMinCommitment bool    `yaml:"spot_min_commitment"`
	ExtraPrice        float64 `yaml:"extra_price"` // as at Google
	MaxVMs            int     `yaml:"max_vms"`     // as at Google
}

// Limits bound the cost, whatever the demand is.
type Limits struct {
	MaxVMs           int     `yaml:"max_vms"`
	MaxVMHoursPerDay float64 `yaml:"max_vm_hours_per_day"`
	// From SoftMaxVMs on, a new VM is only for a job that has waited for SoftMaxWait. 0: there is no soft limit. It counts for each variant by
	// itself, and is for those that have none of their own.
	SoftMaxVMs  int      `yaml:"soft_max_vms"`
	SoftMaxWait Duration `yaml:"soft_max_wait"`
}

// Profile describes one kind of runner.
type Profile struct {
	Variant        `yaml:",inline"`   // of a profile without variants
	IdleTimeout    Duration           `yaml:"idle_timeout"`
	MaxAge         Duration           `yaml:"max_age"`
	WaitForSlot    Wait               `yaml:"wait_for_slot"` // 0: a job that finds no slot gets a new VM at once
	MaxRetries     *int               `yaml:"max_retries"`   // 0: a lost job is not repeated
	Reuse          *bool              `yaml:"reuse"`         // false: a VM gets one job and then goes; nil: true
	DefaultVariant string             `yaml:"default_variant"`
	Variants       map[string]Variant `yaml:"variants"`
}

// Variant describes one kind of VM and how its jobs share it.
type Variant struct {
	Slots        int    `yaml:"slots"`
	JobMemory    Size   `yaml:"job_memory"`
	DockerMemory Size   `yaml:"docker_memory"` // part of JobMemory; 0: the data of Docker is on the disk
	VMs          []Tier `yaml:"vms"`           // tried in order, except with ChooseBy
	// ChooseBy takes the VM with the lowest cost of a job, or the shortest time, instead of the order. Without prices the order counts.
	ChooseBy string   `yaml:"choose_by"`
	MaxPrice float64  `yaml:"max_price"` // USD for each hour of a VM, ExtraPrice included; 0: no limit
	Similar  *float64 `yaml:"similar"`   // the part by which others may be worse than the best and are drawn too
	// The soft limit of this variant. nil: that of Limits.
	SoftMaxVMs  *int      `yaml:"soft_max_vms"`
	SoftMaxWait *Duration `yaml:"soft_max_wait"`
}

func (v Variant) soft() policy.SoftLimit {
	return policy.SoftLimit{MaxVMs: v.SoftMaxVMs, MaxWait: (*time.Duration)(v.SoftMaxWait)}
}

func (v Variant) choose() policy.Choose {
	c := policy.Choose{By: v.ChooseBy, MaxPrice: v.MaxPrice}
	if v.Similar != nil {
		c.Similar = *v.Similar
	}
	return c
}

// Candidates returns the candidates of all tiers, each with the number of its tier, from 1 on.
func (v Variant) Candidates() iter.Seq2[int, *VM] {
	return func(yield func(int, *VM) bool) {
		for i, tier := range v.VMs {
			for j := range tier {
				if !yield(i+1, &tier[j]) {
					return
				}
			}
		}
	}
}

// OneJob tells whether every job gets a new VM.
func (p Profile) OneJob() bool { return p.Reuse != nil && !*p.Reuse }

// All returns the variants by name. A profile without variants has one without a name.
func (p Profile) All() map[string]Variant {
	if len(p.Variants) == 0 {
		return map[string]Variant{"": p.Variant}
	}
	return p.Variants
}

// Tier is one position in the order: candidates of about the same worth. For each new VM one of them is drawn. In the file it is a list of
// candidates, or just one.
type Tier []VM

// UnmarshalYAML reads either.
func (t *Tier) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		return n.Load((*[]VM)(t), yaml.WithKnownFields())
	}
	*t = make(Tier, 1)
	return n.Load(&(*t)[0], yaml.WithKnownFields())
}

// VM is a candidate: one way to create a VM.
type VM struct {
	Type     string `yaml:"type"`
	Zone     string `yaml:"zone"`
	Spot     bool   `yaml:"spot"`
	DiskType string `yaml:"disk_type"`
	// These are for a machine that is larger or smaller than the others. Without them those of the variant count.
	Slots        int   `yaml:"slots"`
	JobMemory    Size  `yaml:"job_memory"`
	DockerMemory *Size `yaml:"docker_memory"` // 0m: on the disk, whatever the variant says
	// JobTime is how long a job takes with all slots in use, compared with the other machines. Only its proportions matter.
	JobTime float64 `yaml:"job_time"`
	Price   float64 `yaml:"price"` // USD for each hour of the machine, if the cloud does not say it
}

func (p Provider) maxVMs() map[string]int {
	all := map[string]int{}
	if p.Google != nil {
		all[CloudGoogle] = p.Google.MaxVMs
	}
	if p.AWS != nil {
		all[CloudAWS] = p.AWS.MaxVMs
	}
	if p.Verda != nil {
		all[CloudVerda] = p.Verda.MaxVMs
	}
	return all
}

// ExtraPrice is that of the cloud of a candidate.
func (p Provider) ExtraPrice(vm *VM) float64 {
	switch in := vm.Cloud(); {
	case in == CloudGoogle && p.Google != nil:
		return p.Google.ExtraPrice
	case in == CloudAWS && p.AWS != nil:
		return p.AWS.ExtraPrice
	case in == CloudVerda && p.Verda != nil:
		return p.Verda.ExtraPrice
	}
	return 0
}

// Share is how the jobs of a VM share it.
type Share struct {
	Slots                   int
	JobMemory, DockerMemory Size
}

// Share returns that of a VM of this candidate.
func (v Variant) Share(vm *VM) Share {
	s := Share{Slots: v.Slots, JobMemory: v.JobMemory, DockerMemory: v.DockerMemory}
	if vm.Slots != 0 {
		s.Slots = vm.Slots
	}
	if vm.JobMemory != 0 {
		s.JobMemory = vm.JobMemory
	}
	if vm.DockerMemory != nil {
		s.DockerMemory = *vm.DockerMemory
	}
	return s
}

// Cloud says by the zone which cloud a candidate belongs to: no two of them name their zones alike. It is empty for something else.
func (v VM) Cloud() string {
	switch {
	case googleZone.MatchString(v.Zone):
		return CloudGoogle
	case awsZone.MatchString(v.Zone):
		return CloudAWS
	case verdaLocation.MatchString(v.Zone):
		return CloudVerda
	}
	return ""
}

// Repository is served by one scale set for each of its profiles.
type Repository struct {
	Name     string   `yaml:"name"` // owner/name
	Profiles []string `yaml:"profiles"`
	Priority int      `yaml:"priority"` // the higher one goes first when there are not enough slots
	Route    bool     `yaml:"route"`    // its workflows may ask the controller where their jobs should run
}

// Status is where the status page, the metrics and the MCP server are.
type Status struct {
	Listen       string      `yaml:"listen"`        // host:port, or :port for every address
	PasswordFile string      `yaml:"password_file"` // for the login that is needed to switch a variant and to change settings; without it the page only reads
	LoginToRead  bool        `yaml:"login_to_read"` // looking at the pages needs the login too
	Prometheus   *Prometheus `yaml:"prometheus"`    // nil: the charts begin again after a restart
}

// Prometheus is where the metrics are collected, to read the history of the charts back.
type Prometheus struct {
	URL      string `yaml:"url"`
	Selector string `yaml:"selector"` // labels of the fleet, like job="runner-fleet"
}

// Choices says where the chosen variants and changed settings are kept. Exactly one is set.
type Choices struct {
	Kubernetes *struct {
		ConfigMap string `yaml:"config_map"` // in the namespace of the controller
	} `yaml:"kubernetes"`
	File *struct {
		Path string `yaml:"path"`
	} `yaml:"file"`
}

// History says where the jobs and VMs of the past are kept, for the statistics only.
type History struct {
	Postgres *struct {
		URLFile string `yaml:"url_file"` // with postgresql://user:password@host:5432/database
	} `yaml:"postgres"`
	KeepDays int `yaml:"keep_days"`
}

// Elsewhere is about the jobs of the repositories that do not run in the fleet. They are only shown, and counted for the limits of Route.
type Elsewhere struct {
	MaxCallsPerHour int     `yaml:"max_calls_per_hour"` // to GitHub, for all repositories
	Places          []Place `yaml:"places"`
	// Repositories are looked at too, but cannot use the fleet: owner/name, or owner/* for all that the App can see.
	Repositories []string `yaml:"repositories"`
	GitHub       *GitHub  `yaml:"github"` // an App that only reads; nil: that of the fleet
}

// GitHubPlace is the place that is known without a configuration: the runners that GitHub hosts.
const GitHubPlace = "GitHub" // as in status

// Place is somewhere else where jobs run.
type Place struct {
	Name    string             `yaml:"name"`
	Labels  []string           `yaml:"labels"`  // patterns with *; the job asks for one of them
	Runners []string           `yaml:"runners"` // or the name of the runner fits one of these patterns
	Prices  map[string]float64 `yaml:"prices"`  // USD for each minute, by patterns of the label; 0: it costs nothing
	// CountsAs is how many minutes the place counts for one of the clock, by patterns of the label. Without one it is 1.
	CountsAs map[string]float64 `yaml:"counts_as"`
	// FreeMinutes are those of a month that the place gives for nothing, as it counts them. Jobs on them have no cost.
	FreeMinutes FreeMinutes `yaml:"free_minutes_per_month"`
	// What stands for it in lists: one or two signs, or a picture. Without both it is the first letter of the name.
	Icon     string `yaml:"icon"`
	IconFile string `yaml:"icon_file"`
}

// Duration is written like 90s, 5m or 12h.
type Duration time.Duration

// UnmarshalText reads a duration.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("%q is not a duration like 5m or 12h", b)
	}
	*d = Duration(v)
	return nil
}

// Wait is a duration, or forever.
type Wait time.Duration

// UnmarshalText reads one.
func (w *Wait) UnmarshalText(b []byte) error {
	if string(b) == "forever" {
		*w = Wait(policy.Forever)
		return nil
	}
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return fmt.Errorf("%q is not a duration like 10m, and not forever", b)
	}
	*w = Wait(v)
	return nil
}

// Size is a number of bytes, written like 512m or 6g.
type Size int64

// UnmarshalText reads a size.
func (s *Size) UnmarshalText(b []byte) error {
	text := strings.ToLower(string(b))
	shift := map[string]int{"m": 20, "g": 30}
	if len(text) > 1 {
		n, err := strconv.ParseInt(text[:len(text)-1], 10, 32)
		if by, ok := shift[text[len(text)-1:]]; ok && err == nil {
			*s = Size(n << by)
			return nil
		}
	}
	return fmt.Errorf("%q is not a size like 512m or 6g", b)
}

// Load reads and checks a file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse reads the content of a file, fills in the defaults, and reports everything that is wrong with it at once.
func Parse(b []byte) (*Config, error) {
	var c Config
	if err := yaml.Load(b, &c, yaml.WithKnownFields()); err != nil {
		return nil, err
	}
	c.setDefaults()
	return &c, c.check()
}

func (c *Config) setDefaults() {
	if g := c.Provider.Google; g != nil {
		setDefault(&g.DiskGB, 50)
	}
	if a := c.Provider.AWS; a != nil {
		setDefault(&a.DiskGB, 50)
		setDefault(&a.Image, "runner-fleet")
	}
	if v := c.Provider.Verda; v != nil {
		setDefault(&v.DiskGB, 50)
		setDefault(&v.Image, "24.04.base")
		setDefault(&v.Bundle, "runner-fleet/bundle")
		if v.MinBalance == nil {
			v.MinBalance = new(10.0)
		}
		if v.GuardWithin == nil {
			v.GuardWithin = new(Duration(time.Hour))
		}
	}
	setDefault(&c.Limits.SoftMaxWait, Duration(15*time.Minute))
	if c.Elsewhere != nil {
		setDefault(&c.Elsewhere.MaxCallsPerHour, 1000)
	}
	if c.History != nil {
		setDefault(&c.History.KeepDays, 365)
	}
	for name, p := range c.Profiles {
		setDefault(&p.IdleTimeout, Duration(5*time.Minute))
		setDefault(&p.MaxAge, Duration(12*time.Hour))
		if p.MaxRetries == nil {
			three := 3
			p.MaxRetries = &three
		}
		if p.ChooseBy != "" && p.Similar == nil {
			p.Similar = new(similar)
		}
		for name, v := range p.Variants {
			if v.ChooseBy != "" && v.Similar == nil {
				v.Similar = new(similar)
				p.Variants[name] = v
			}
		}
		for _, v := range p.All() {
			for _, vm := range v.Candidates() {
				setDefault(&vm.DiskType, map[string]string{CloudGoogle: "pd-balanced", CloudAWS: "gp3", CloudVerda: "NVMe"}[vm.Cloud()])
			}
		}
		c.Profiles[name] = p
	}
}

// similar is the default of Variant.Similar. Prices change all the time, so a smaller difference means little.
const similar = 0.1

func setDefault[T comparable](v *T, def T) {
	var zero T
	if *v == zero {
		*v = def
	}
}

var (
	// The name of the fleet becomes a label and the beginning of the names of VMs and runners.
	fleetName   = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,28}[a-z0-9])?$`)
	profileName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	watchedName = regexp.MustCompile(`^[A-Za-z0-9-]+/([*]|[A-Za-z0-9._-]+)$`)
	repoName    = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)
	// A name in Kubernetes, without dots.
	kubernetesName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	googleName     = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)
	googleImage    = regexp.MustCompile(`^projects/[a-z0-9.:-]+/global/images/(family/)?[a-z0-9-]+$`)
	googleZone     = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+-[a-z]$`)
	awsRegion      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	awsZone        = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+[a-z]$`)
	awsType        = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+$`)
	awsBucket      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	awsName        = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	awsRole        = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$`)
	awsDisk        = regexp.MustCompile(`^gp[23]$`)
	// Such as FIN-03 or us-southwest-1. The second kind looks like a region of AWS, whose zones have a letter at the end.
	verdaLocation = regexp.MustCompile(`^([A-Z]{2,4}-[0-9]{2}|[a-z]{2}(-[a-z]+)+-[0-9]+)$`)
	// Such as CPU-TURIN.8V.32G. The capital letter at the end tells it from a type of AWS.
	verdaType    = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[0-9]+[A-Z])+$`)
	verdaDisk    = regexp.MustCompile(`^NVMe$`)
	verdaName    = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	bucketRegion = regexp.MustCompile(`^[a-z0-9-]+$`)
	bucketPath   = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
)

type checker struct{ errs []error }

func (c *checker) that(ok bool, format string, args ...any) {
	if !ok {
		c.errs = append(c.errs, fmt.Errorf(format, args...))
	}
}

func (c *Config) check() error {
	var k checker
	k.that(fleetName.MatchString(c.Fleet), "fleet: need a name of lowercase letters, digits and dashes, at most 30 long")
	k.that(c.GitHub.AppID > 0, "github.app_id: missing")
	k.that(c.GitHub.PrivateKeyFile != "", "github.private_key_file: missing")

	k.that(len(c.Provider.Names()) > 0, "provider: need at least one of google, aws and verda")
	if g := c.Provider.Google; g != nil {
		k.that(googleName.MatchString(g.Project), "provider.google.project: need the id of a project")
		k.that(googleName.MatchString(g.Subnet), "provider.google.subnet: need the name of a subnet")
		k.that(googleImage.MatchString(g.Image), "provider.google.image: need projects/<project>/global/images/<name> or .../images/family/<name>")
		k.that(g.DiskGB >= 20, "provider.google.disk_gb: need at least 20, the size of the image")
		k.that(isPrice(g.ExtraPrice), "provider.google.extra_price: need USD for each hour, like 0.01")
		k.that(g.MaxVMs >= 0 && g.MaxVMs <= c.Limits.MaxVMs, "provider.google.max_vms: need at most limits.max_vms")
	}

	if a := c.Provider.AWS; a != nil {
		k.that(awsBucket.MatchString(a.Bucket), "provider.aws.bucket: need the name of a bucket, without dots")
		k.that(awsRegion.MatchString(a.BucketRegion), "provider.aws.bucket_region: need a region like eu-central-1")
		for _, n := range []struct{ key, value string }{
			{"subnet", a.Subnet}, {"security_group", a.SecurityGroup}, {"image", a.Image}, {"instance_profile", a.InstanceProfile},
		} {
			k.that(awsName.MatchString(n.value), "provider.aws.%s: need a name of letters, digits, dots, dashes and underscores", n.key)
		}
		k.that(awsRole.MatchString(a.ScheduleRole), "provider.aws.schedule_role: need arn:aws:iam::<account>:role/<name>")
		k.that(a.DiskGB >= 20, "provider.aws.disk_gb: need at least 20, the size of the image")
		k.that(isPrice(a.ExtraPrice), "provider.aws.extra_price: need USD for each hour, like 0.01")
		k.that(a.MaxVMs >= 0 && a.MaxVMs <= c.Limits.MaxVMs, "provider.aws.max_vms: need at most limits.max_vms")
	}

	if v := c.Provider.Verda; v != nil {
		for _, f := range []struct{ key, value string }{
			{"client_id_file", v.ClientIDFile}, {"client_secret_file", v.ClientSecretFile}, {"access_key_file", v.AccessKeyFile}, {"secret_key_file", v.SecretKeyFile},
		} {
			k.that(f.value != "", "provider.verda.%s: missing", f.key)
		}
		k.that(awsBucket.MatchString(v.Bucket), "provider.verda.bucket: need the name of a bucket, without dots")
		at, err := url.Parse(v.BucketEndpoint)
		k.that(err == nil && at.Scheme == "https" && at.Host != "" && at.User == nil && strings.Trim(at.Path, "/") == "" && at.RawQuery == "",
			"provider.verda.bucket_endpoint: need an address like https://objects.example.com")
		k.that(bucketRegion.MatchString(v.BucketRegion), "provider.verda.bucket_region: need the region of the bucket")
		k.that(verdaName.MatchString(v.Image), "provider.verda.image: need the name of an image of Verda, like 24.04.base")
		k.that(bucketPath.MatchString(v.Bundle), "provider.verda.bundle: need a directory in the bucket, like runner-fleet/bundle")
		k.that(v.DiskGB >= 30, "provider.verda.disk_gb: need at least 30")
		k.that(*v.MinBalance >= 0, "provider.verda.min_balance: need 0 or more")
		k.that(*v.GuardWithin == 0 || *v.GuardWithin >= Duration(5*time.Minute), "provider.verda.guard_within: need 5m or more, or 0s")
		k.that(isPrice(v.ExtraPrice), "provider.verda.extra_price: need USD for each hour, like 0.01")
		k.that(v.MaxVMs >= 0 && v.MaxVMs <= c.Limits.MaxVMs, "provider.verda.max_vms: need at most limits.max_vms")
		for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
			for _, variant := range c.Profiles[name].All() {
				for _, vm := range variant.Candidates() {
					k.that(vm.Cloud() != CloudVerda || c.Profiles[name].MaxAge <= Duration(160*time.Hour),
						"profiles.%s.max_age: need at most 160h with a VM at Verda, because the links to its mailbox end after a week", name)
				}
			}
		}
	}

	// Both limits are required: nobody should find out by the bill that there was none.
	k.that(c.Limits.MaxVMs > 0, "limits.max_vms: need a number above 0")
	k.softLimit("limits", c.Limits.SoftMaxVMs, c.Limits.SoftMaxWait, c.Limits.MaxVMs)
	k.that(c.Limits.MaxVMHoursPerDay > 0, "limits.max_vm_hours_per_day: need a number above 0")

	k.that(len(c.Profiles) > 0, "profiles: need at least one")
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		p := c.Profiles[name]
		for variant, v := range p.All() {
			at := "profiles." + name
			if variant != "" {
				at += ".variants." + variant
			}
			vms, wait := 0, Duration(1)
			if v.SoftMaxVMs != nil {
				vms = *v.SoftMaxVMs
			}
			if v.SoftMaxWait != nil {
				wait = *v.SoftMaxWait
			}
			k.softLimit(at, vms, wait, c.Limits.MaxVMs)
		}
		p.check(&k, name, c.Provider.Names())
	}

	k.that(len(c.Repositories) > 0, "repositories: need at least one")
	seen := map[string]bool{}
	for i, r := range c.Repositories {
		k.that(repoName.MatchString(r.Name), "repositories[%d].name: need owner/name", i)
		name := strings.ToLower(r.Name) // GitHub makes no difference
		k.that(!seen[name], "repositories[%d].name: %s is there twice", i, r.Name)
		seen[name] = true
		k.that(len(r.Profiles) > 0, "repositories[%d].profiles: missing", i)
		for j, p := range r.Profiles {
			_, known := c.Profiles[p]
			k.that(known, "repositories[%d].profiles: there is no profile %q", i, p)
			k.that(!slices.Contains(r.Profiles[:j], p), "repositories[%d].profiles: %q is there twice", i, p)
		}
	}
	if c.Status != nil {
		_, port, err := net.SplitHostPort(c.Status.Listen)
		n, bad := strconv.ParseUint(port, 10, 16)
		k.that(err == nil && bad == nil && n > 0, "status.listen: need an address like :8080 or 127.0.0.1:8080")
		if p := c.Status.Prometheus; p != nil {
			at, err := url.Parse(p.URL)
			k.that(err == nil && (at.Scheme == "http" || at.Scheme == "https") && at.Host != "" && at.User == nil && at.RawQuery == "",
				"status.prometheus.url: need an address like http://prometheus:9090, without a password")
			k.that(!strings.ContainsAny(p.Selector, "{}"), "status.prometheus.selector: need labels without braces, like job=\"runner-fleet\"")
		}
		k.that(c.Status.PasswordFile == "" || c.Status.LoginToRead || c.Choices != nil, "status.password_file: it needs choices, where the page keeps what somebody chose, or login_to_read")
		k.that(!c.Status.LoginToRead || c.Status.PasswordFile != "", "status.login_to_read: it needs password_file")
	}
	if o := c.Choices; o != nil {
		k.that((o.Kubernetes == nil) != (o.File == nil), "choices: need exactly one of kubernetes and file")
		k.that(o.Kubernetes == nil || kubernetesName.MatchString(o.Kubernetes.ConfigMap), "choices.kubernetes.config_map: need the name of a ConfigMap")
		k.that(o.File == nil || o.File.Path != "", "choices.file.path: missing")
	}
	if h := c.History; h != nil {
		k.that(h.Postgres != nil && h.Postgres.URLFile != "", "history.postgres.url_file: missing")
		k.that(h.KeepDays >= 2 && h.KeepDays <= 3650, "history.keep_days: need 2 to 3650")
	}
	if e := c.Elsewhere; e != nil {
		e.check(&k)
		for i, p := range e.Places {
			k.that(!p.FreeMinutes.Counted() || c.History != nil, "elsewhere.places[%d].free_minutes_per_month: it needs history, where the minutes of the month are kept", i)
		}
	}
	c.checkRoute(&k)
	return errors.Join(k.errs...)
}

// FreeMinutes is a number, or all if the place never costs anything. 0: none are known.
type FreeMinutes float64

// Counted tells whether they can be used up.
func (m FreeMinutes) Counted() bool { return m > 0 && !math.IsInf(float64(m), 1) }

// UnmarshalYAML reads either.
func (m *FreeMinutes) UnmarshalYAML(n *yaml.Node) error {
	if n.Value == "all" {
		*m = FreeMinutes(math.Inf(1))
		return nil
	}
	return n.Load((*float64)(m))
}

func (e *Elsewhere) check(k *checker) {
	k.that(e.MaxCallsPerHour >= 100 && e.MaxCallsPerHour <= 3000, "elsewhere.max_calls_per_hour: need 100 to 3000")
	watched := map[string]bool{}
	for i, r := range e.Repositories {
		k.that(watchedName.MatchString(r), "elsewhere.repositories[%d]: need owner/name, or owner/* for all of them", i)
		k.that(!watched[strings.ToLower(r)], "elsewhere.repositories[%d]: %s is there twice", i, r)
		watched[strings.ToLower(r)] = true
	}
	if e.GitHub != nil {
		k.that(e.GitHub.AppID > 0, "elsewhere.github.app_id: missing")
		k.that(e.GitHub.PrivateKeyFile != "", "elsewhere.github.private_key_file: missing")
	}
	pattern := func(s string) bool {
		_, err := path.Match(s, "")
		return s != "" && err == nil
	}
	seen := map[string]bool{"": true, "all": true, "fleet": true, "elsewhere": true, "other": true} // the page has these words
	for i, p := range e.Places {
		at := fmt.Sprintf("elsewhere.places[%d]", i)
		name := strings.ToLower(p.Name)
		k.that(!seen[name] && len(p.Name) <= 30, "%s.name: need a name of its own, at most 30 long, and not all, fleet, elsewhere or other", at)
		seen[name] = true
		k.that(len(p.Labels) > 0 || len(p.Runners) > 0 || p.Name == GitHubPlace, "%s.labels: missing, and there are no runners either", at)
		k.that(p.Icon == "" || p.IconFile == "", "%s: need icon or icon_file, not both", at)
		k.that(p.Name != GitHubPlace || p.Icon == "" && p.IconFile == "", "%s: GitHub has its own icon", at)
		k.that(shortIcon(p.Icon), "%s.icon: need one or two signs, or one emoji, and not %q", at, p.Icon)
		for _, r := range p.Runners {
			k.that(pattern(r), "%s.runners: need names like example-* and not %q", at, r)
		}
		for _, l := range p.Labels {
			k.that(pattern(l), "%s.labels: need labels like example-* and not %q", at, l)
		}
		for _, l := range slices.Sorted(maps.Keys(p.Prices)) {
			k.that(pattern(l), "%s.prices: need labels like example-* and not %q", at, l)
			k.that(isPrice(p.Prices[l]), "%s.prices.%s: need USD for each minute, like 0.006", at, l)
		}
		k.that(p.FreeMinutes >= 0, "%s.free_minutes_per_month: need a number of minutes, or all", at)
		for _, l := range slices.Sorted(maps.Keys(p.CountsAs)) {
			k.that(pattern(l), "%s.counts_as: need labels like example-* and not %q", at, l)
			k.that(p.CountsAs[l] >= 0 && p.CountsAs[l] <= 1000, "%s.counts_as.%s: need how many minutes the place counts for one, like 2, at most 1000", at, l)
		}
	}
}

// shortIcon tells whether a text is as short as an icon. An emoji can have more parts than one sees, but none of them is a letter.
func shortIcon(s string) bool {
	most := 2
	if !strings.ContainsFunc(s, func(r rune) bool { return r < 0x2000 }) {
		most = 8
	}
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= most && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func (c *checker) softLimit(at string, vms int, wait Duration, maxVMs int) {
	c.that(vms >= 0 && vms <= max(0, maxVMs), "%s.soft_max_vms: need a number from 0 to max_vms", at)
	c.that(wait > 0, "%s.soft_max_wait: need more than 0", at)
}

func (p Profile) check(k *checker, name string, clouds []string) {
	at := "profiles." + name
	k.that(profileName.MatchString(name), "%s: need a name of lowercase letters, digits and dashes, at most 40 long", at)
	k.that(p.IdleTimeout > 0, "%s.idle_timeout: need more than 0", at)
	k.that(p.MaxAge >= Duration(10*time.Minute) && p.MaxAge <= Duration(7*24*time.Hour), "%s.max_age: need 10m to 168h", at)
	k.that(p.WaitForSlot >= 0, "%s.wait_for_slot: need 0 or more, or forever", at)
	k.that(*p.MaxRetries >= 0 && *p.MaxRetries <= 20, "%s.max_retries: need 0 to 20", at)
	if p.OneJob() {
		for _, v := range p.All() {
			one := v.Slots <= 1 // 0 is reported below
			for _, vm := range v.Candidates() {
				one = one && v.Share(vm).Slots <= 1
			}
			k.that(one, "%s.reuse: false needs slots: 1 for every kind of VM, because each job gets a VM of its own", at)
		}
	}
	if p.Variants == nil {
		k.that(p.DefaultVariant == "", "%s.default_variant: there are no variants", at)
		p.Variant.check(k, at, clouds)
		return
	}
	k.that(p.Slots == 0 && p.JobMemory == 0 && p.DockerMemory == 0 && p.VMs == nil,
		"%s: slots, job_memory, docker_memory and vms belong into each of the variants", at)
	k.that(p.ChooseBy == "" && p.MaxPrice == 0 && p.Similar == nil, "%s: choose_by, max_price and similar belong into the variants", at)
	k.that(p.SoftMaxVMs == nil && p.SoftMaxWait == nil, "%s: soft_max_vms and soft_max_wait belong into the variants, or below limits for all", at)
	_, known := p.Variants[p.DefaultVariant]
	k.that(known, "%s.default_variant: need one of the variants", at)
	for _, variant := range slices.Sorted(maps.Keys(p.Variants)) {
		at := at + ".variants." + variant
		k.that(profileName.MatchString(variant), "%s: need a name of lowercase letters, digits and dashes, at most 40 long", at)
		p.Variants[variant].check(k, at, clouds)
	}
}

func (v Variant) check(k *checker, at string, clouds []string) {
	own := Share{v.Slots, v.JobMemory, v.DockerMemory}
	own.check(k, at)
	k.that(v.ChooseBy == "" || v.ChooseBy == policy.ByCost || v.ChooseBy == policy.ByTime, "%s.choose_by: need cost or time", at)
	k.that(isPrice(v.MaxPrice), "%s.max_price: need USD for each hour of a VM, like 0.25", at)
	k.that(v.Similar == nil || *v.Similar >= 0 && *v.Similar <= 1, "%s.similar: need a part from 0 to 1, like 0.1", at)
	k.that(v.ChooseBy != "" || v.MaxPrice == 0 && v.Similar == nil, "%s: max_price and similar need choose_by", at)
	k.that(len(v.VMs) > 0, "%s.vms: need at least one", at)
	for i, tier := range v.VMs {
		at := fmt.Sprintf("%s.vms[%d]", at, i)
		k.that(len(tier) > 0, "%s: need at least one", at)
		for j, vm := range tier {
			at := at
			if len(tier) > 1 {
				at += fmt.Sprintf("[%d]", j)
			}
			if s := v.Share(&vm); s != own {
				s.check(k, at)
			}
			k.that(vm.JobTime == 0 || vm.JobTime >= 0.01 && vm.JobTime <= 100, "%s.job_time: need a number from 0.01 to 100", at)
			k.that(vm.JobTime != 0 || v.ChooseBy == "", "%s.job_time: missing; choose_by needs it for every kind of VM", at)
			k.that(isPrice(vm.Price), "%s.price: need USD for each hour of the machine, like 0.2", at)
			k.that(vm.Price > 0 || vm.Spot || v.MaxPrice == 0, "%s.price: missing; the clouds only tell the prices of Spot VMs, so max_price needs it", at)
			types, disks := googleName, googleName
			switch vm.Cloud() {
			case "":
				k.that(false, "%s.zone: need a zone like europe-west1-b (Google), eu-central-1a (AWS), or FIN-01 or us-southwest-1 (Verda)", at)
				continue
			case CloudAWS:
				types, disks = awsType, awsDisk
			case CloudVerda:
				if awsRegion.MatchString(vm.Zone) && awsType.MatchString(vm.Type) {
					k.that(false, "%s.zone: %s is no zone of AWS, because a letter is missing at the end", at, vm.Zone)
					continue
				}
				types, disks = verdaType, verdaDisk
			}
			k.that(slices.Contains(clouds, vm.Cloud()), "%s.zone: %s belongs to a cloud that is not configured: provider.%s is missing", at, vm.Zone, vm.Cloud())
			k.that(types.MatchString(vm.Type), "%s.type: need a machine type of that cloud", at)
			k.that(disks.MatchString(vm.DiskType), "%s.disk_type: need a disk type of that cloud", at)
		}
	}
}

func isPrice(usd float64) bool { return usd >= 0 && usd <= 1000 }

func (s Share) check(k *checker, at string) {
	k.that(s.Slots >= 1 && s.Slots <= 32, "%s.slots: need 1 to 32", at)
	k.that(s.JobMemory >= 512<<20, "%s.job_memory: need at least 512m", at)
	k.that(s.DockerMemory == 0 || s.DockerMemory >= 256<<20 && s.DockerMemory <= s.JobMemory-256<<20,
		"%s.docker_memory: need at least 256m, and 256m less than job_memory, which it is a part of", at)
}

// MaxAge is the longest one of all profiles.
func (c *Config) MaxAge() (most time.Duration) {
	for _, p := range c.Profiles {
		most = max(most, time.Duration(p.MaxAge))
	}
	return most
}

// Policy returns the settings that the decisions depend on.
func (c *Config) Policy() policy.Settings {
	s := policy.Settings{
		MaxVMs: c.Limits.MaxVMs, MaxVMHours: c.Limits.MaxVMHoursPerDay, Profiles: map[string]policy.Profile{},
		SoftMaxVMs: c.Limits.SoftMaxVMs, SoftMaxWait: time.Duration(c.Limits.SoftMaxWait),
	}
	for name, most := range c.Provider.maxVMs() {
		if most > 0 {
			if s.MaxVMsIn == nil {
				s.MaxVMsIn = map[string]int{}
			}
			s.MaxVMsIn[name] = most
		}
	}
	for name, p := range c.Profiles {
		own := policy.Profile{
			Slots: p.Slots, IdleTimeout: time.Duration(p.IdleTimeout), MaxAge: time.Duration(p.MaxAge),
			WaitForSlot: time.Duration(p.WaitForSlot), NoReuse: p.OneJob(),
			Variants: map[string]policy.Variant{}, Default: p.DefaultVariant, Choose: p.choose(), Soft: p.soft(),
		}
		for variant, v := range p.Variants {
			own.Variants[variant] = policy.Variant{Slots: v.Slots, Choose: v.choose(), Soft: v.soft()}
		}
		s.Profiles[name] = own
	}
	return s
}
