package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/simulate"
)

func runSimulate(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("simulate", flag.ContinueOnError)
	path := flags.String("config", "runner-fleet.yaml", "configuration `file`")
	name := flags.String("profile", "", "`name` of the profile that all jobs are for (default: the only one)")
	variant := flags.String("variant", "", "`name` of the variant of the profile (default: the default variant)")
	list := flags.String("jobs", "", "CSV `file` with the columns queued (RFC 3339) and seconds")
	slots := flags.String("slots", "", "`numbers` of slots to compare, like 1,2,4 (default: the configured ones, of each kind of VM)")
	idle := flags.String("idle-timeout", "", "idle `times` to compare, like 2m,10m (default: the configured one)")
	hold := flags.String("wait-for-slot", "", "`times` to compare that jobs wait before a new VM that they would not fill, like 0,10m,forever (default: the configured one)")
	vms := flags.String("max-vms", "", "`numbers` of VMs to compare (default: the configured one)")
	soft := flags.String("soft-max-vms", "", "`numbers` to compare from which on a VM is only for a job that has waited, 0 for none (default: the configured one)")
	softWait := flags.String("soft-max-wait", "", "`times` to compare that such a job has waited (default: the configured one)")
	price := flags.Float64("price", 0, "`price` of one VM for one hour, in any currency (default: the configured one of each kind of VM, if all have one)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	c, err := config.Load(*path)
	if err != nil {
		return err
	}
	if *name == "" && len(c.Profiles) == 1 {
		*name = slices.Collect(maps.Keys(c.Profiles))[0]
	}
	profile, ok := c.Policy().Profiles[*name]
	if !ok {
		return fmt.Errorf("-profile: need one of %s", strings.Join(slices.Sorted(maps.Keys(c.Profiles)), ", "))
	}
	if *variant == "" {
		*variant = profile.Default
	}
	configured, ok := profile.SlotsOf(*variant)
	if !ok {
		return fmt.Errorf("-variant: %s has no variant %q", *name, *variant)
	}
	base := c.Policy()
	f, err := os.Open(*list)
	if err != nil {
		return err
	}
	defer f.Close()
	jobs, err := simulate.ReadJobs(f)
	if err != nil {
		return fmt.Errorf("%s: %w", *list, err)
	}
	var ways []policy.Candidate // one with the slots of the profile if they are compared
	var sizes []int
	if kind := c.Profiles[*name].All()[*variant]; *slots == "" {
		for tier, vm := range kind.Candidates() {
			way := policy.Candidate{ID: policy.CandidateID{Profile: *name, Index: len(ways)}, Cloud: vm.Cloud(), Tier: tier, Slots: kind.Share(vm).Slots, Spot: vm.Spot, JobTime: vm.JobTime}
			if vm.Price > 0 {
				way.Price = vm.Price + c.Provider.ExtraPrice(vm)
			}
			ways = append(ways, way)
			sizes = append(sizes, kind.Share(vm).Slots)
		}
	}
	allSlots, err := values(*slots, configured, positive)
	if err != nil {
		return fmt.Errorf("-slots: %w", err)
	}
	allIdle, err := values(*idle, profile.IdleTimeout, time.ParseDuration)
	if err != nil {
		return fmt.Errorf("-idle-timeout: %w", err)
	}
	allHolds, err := values(*hold, profile.WaitForSlot, func(s string) (time.Duration, error) {
		var w config.Wait
		err := w.UnmarshalText([]byte(s))
		if err == nil && w < 0 {
			err = fmt.Errorf("%s is too short", s)
		}
		return time.Duration(w), err
	})
	if err != nil {
		return fmt.Errorf("-wait-for-slot: %w", err)
	}
	allVMs, err := values(*vms, base.MaxVMs, positive)
	if err != nil {
		return fmt.Errorf("-max-vms: %w", err)
	}

	softVMs, softTime := base.SoftOf(*name, *variant)
	allSofts, err := values(*soft, softVMs, notNegative)
	if err != nil {
		return fmt.Errorf("-soft-max-vms: %w", err)
	}
	allSoftWaits, err := values(*softWait, softTime, time.ParseDuration)
	if err != nil {
		return fmt.Errorf("-soft-max-wait: %w", err)
	}

	type choice struct {
		profile  policy.Profile
		settings policy.Settings
	}
	choices := []choice{{policy.Profile{MaxAge: profile.MaxAge, NoReuse: profile.NoReuse, Choose: profile.ChooseOf(*variant)}, policy.Settings{MaxVMHours: base.MaxVMHours}}}
	choices = each(choices, allSlots, func(c *choice, n int) { c.profile.Slots = n })
	choices = each(choices, allIdle, func(c *choice, d time.Duration) { c.profile.IdleTimeout = d })
	choices = each(choices, allHolds, func(c *choice, d time.Duration) { c.profile.WaitForSlot = d })
	choices = each(choices, allVMs, func(c *choice, n int) { c.settings.MaxVMs = n })
	choices = each(choices, allSofts, func(c *choice, n int) { c.settings.SoftMaxVMs = n })
	choices = each(choices, allSoftWaits, func(c *choice, d time.Duration) { c.settings.SoftMaxWait = d })

	t := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(t, "slots\tidle\tfor slot\tmax VMs\tsoft\tjobs\tVMs created\tat once\tVM hours\tslots used\twait 50 %\t95 %\tlongest\tcost\t")
	for _, c := range choices {
		p, s := c.profile, c.settings
		s.Profiles = map[string]policy.Profile{*name: p}
		r, err := simulate.Run(s, ways, []policy.Queue{{Profile: *name}}, simulate.DefaultDelays, jobs)
		if err != nil {
			return err
		}
		used, cost, softLimit := 0.0, "-", "-"
		size := strconv.Itoa(p.Slots)
		if len(sizes) > 0 {
			if size = strconv.Itoa(slices.Min(sizes)); slices.Max(sizes) > slices.Min(sizes) {
				size += "-" + strconv.Itoa(slices.Max(sizes))
			}
		}
		if r.VMTime > 0 {
			used = 100 * r.JobTime.Hours() / r.SlotTime.Hours()
		}
		if *price > 0 {
			cost = fmt.Sprintf("%.2f", r.VMTime.Hours()**price)
		} else if len(ways) > 0 && !slices.ContainsFunc(ways, func(w policy.Candidate) bool { return w.Price == 0 }) {
			cost = fmt.Sprintf("%.2f", r.Cost)
		}
		if s.SoftMaxVMs > 0 {
			softLimit = fmt.Sprintf("%d, %s", s.SoftMaxVMs, short(s.SoftMaxWait))
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%d\t%s\t%d\t%d\t%d\t%.1f\t%.0f %%\t%s\t%s\t%s\t%s\t\n", size, short(p.IdleTimeout), short(p.WaitForSlot), s.MaxVMs,
			softLimit, r.Jobs, r.VMs, r.MostVMs, r.VMTime.Hours(), used, short(r.Wait(0.5)), short(r.Wait(0.95)), short(r.Wait(1)), cost)
	}
	return t.Flush()
}

// each combines all choices with all values of one more setting.
func each[C, V any](choices []C, values []V, set func(*C, V)) []C {
	var all []C
	for _, c := range choices {
		for _, v := range values {
			set(&c, v)
			all = append(all, c)
		}
	}
	return all
}

func notNegative(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err == nil && n < 0 {
		err = fmt.Errorf("%d is too small", n)
	}
	return n, err
}

func positive(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err == nil && n < 1 {
		err = fmt.Errorf("%d is too small", n)
	}
	return n, err
}

// values reads a list like 1,2,4. Without a list there is one choice, the configured value.
func values[T any](list string, configured T, parse func(string) (T, error)) ([]T, error) {
	if list == "" {
		return []T{configured}, nil
	}
	var all []T
	for s := range strings.SplitSeq(list, ",") {
		v, err := parse(strings.TrimSpace(s))
		if err != nil {
			return nil, err
		}
		all = append(all, v)
	}
	return all, nil
}

// short writes 5m instead of 5m0s.
func short(d time.Duration) string {
	if d == policy.Forever {
		return "forever"
	}
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
