package verda

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const (
	// cleanEvery is how often a controller cleans up.
	cleanEvery = 5 * time.Minute
	// settled is how old something must be before it counts as left over: a creation may still be under way.
	settled = 15 * time.Minute
	// forget is when the objects of a VM are deleted. It is later than all that anybody reads.
	forget = 9 * 24 * time.Hour
)

// Guard looks once at everything that the fleet has at Verda, and deletes what should not exist any more: instances after their end, those that are
// switched off, and disks without an instance. It needs no controller. Its sign in the bucket allows the controller to create VMs.
func (v *Verda) Guard(ctx context.Context) error {
	own, err := v.own(ctx)
	if err != nil {
		return fmt.Errorf("guard: %w", err)
	}
	v.log.Info("instances of the fleet", "count", len(own))
	if err := v.clean(ctx, own, true); err != nil {
		return fmt.Errorf("guard: %w", err) // and no sign: a guard that cannot delete is none
	}
	if err := v.bucket.Write(ctx, v.guardKey(), time.Now().UTC()); err != nil {
		return fmt.Errorf("guard: sign for the controller: %w", err)
	}
	if v.settings.MinBalance > 0 {
		amount, currency, err := v.api.balance(ctx)
		if err != nil {
			return fmt.Errorf("guard: balance: %w", err)
		}
		if amount < v.settings.MinBalance {
			return fmt.Errorf("guard: the balance is below min_balance, %g %s, so no VM is created; at zero Verda ends all of them", v.settings.MinBalance, currency)
		}
	}
	return nil
}

// over says why an instance should not exist any more, or nothing.
func (i instance) over(now time.Time, alsoStopped bool, longest time.Duration) string {
	end := i.Created.Add(longest)
	if at, err := strconv.ParseInt(i.Tags.get(tagEnd), 10, 64); err == nil {
		end = time.Unix(at, 0)
	}
	switch {
	case i.Status == "deleting":
		return ""
	case now.After(end):
		return "it is past its end"
	case alsoStopped && i.phase() == stopped && now.Sub(i.Created) > settled:
		return "it is off, but still costs"
	}
	return ""
}

// clean goes on after a failure, because each thing that is left costs money. The controller deletes stopped VMs by itself, and knows more about them.
func (v *Verda) clean(ctx context.Context, own []instance, alsoStopped bool) error {
	now := time.Now()
	var errs []error
	for _, i := range own {
		why := i.over(now, alsoStopped, v.settings.MaxRunTime)
		if why == "" {
			continue
		}
		v.log.Warn("delete an instance that is left over", "vm", i.Hostname, "id", i.ID, "status", i.Status, "created", i.Created, "reason", why)
		if err := v.end(ctx, i); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", i.Hostname, err))
		}
	}
	for _, place := range []string{"/volumes", "/volumes/trash"} {
		all, err := v.api.volumes(ctx, place)
		if err != nil {
			errs = append(errs, fmt.Errorf("list %s: %w", place, err))
			continue
		}
		for _, d := range all {
			loose := place != "/volumes" && !d.Permanent || d.Status == "detached" && (d.Instance == nil || *d.Instance == "")
			if d.Tags.get(tagFleet) != v.settings.Fleet || !loose || now.Sub(d.Created) < settled {
				continue
			}
			v.log.Warn("delete a disk that is left over", "name", d.Name, "id", d.ID, "status", d.Status, "created", d.Created)
			if err := v.api.deleteVolume(ctx, d.ID); err != nil {
				errs = append(errs, fmt.Errorf("delete the disk %s: %w", d.Name, err))
			}
		}
	}
	for _, directory := range []string{"mail", "lives"} {
		if err := v.bucket.Prune(ctx, directory, now.Add(-forget)); err != nil {
			v.log.Warn("old objects are not deleted", "error", err) // they cost next to nothing
		}
	}
	return errors.Join(errs...)
}
