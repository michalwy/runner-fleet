// Package verda creates VMs at Verda. That cloud has no mailbox for a VM, no end for a VM that is set beforehand, no keys with fewer rights and no
// notice before it takes a Spot VM back. So the mailbox and the memory are in a bucket, a VM only gets links to its own two objects, and a second
// program, the guard, ends what outlives the controller. See section 6b of the design.
package verda

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/cloud/bucket"
)

const (
	tagFleet   = "runner-fleet"
	tagProfile = "runner-fleet-profile"
	tagVariant = "runner-fleet-variant"
	// tagEnd is when an instance must be gone, in seconds since 1970. The guard needs nothing else to know it.
	tagEnd = "runner-fleet-end"

	// pollEvery is how often Create asks whether the VM runs. Verda allows 60 calls a minute for each path and 500 for all.
	pollEvery = 5 * time.Second
	// lag is how long a new VM may be missing in an answer.
	lag = 2 * time.Minute
	// startTime is how long a VM may take until its agent reports, because it installs everything first.
	startTime = 10 * time.Minute
	// askAgain is how long the balance and the sign of the guard are believed.
	askAgain = time.Minute
	// seenEvery is how often it is written down that a controller watches.
	seenEvery = time.Minute
	// linkSpare is how much longer than the VM its links live.
	linkSpare = time.Hour
)

// Settings say where and how VMs are created.
type Settings struct {
	Fleet  string
	Image  string // of Verda, a plain Ubuntu 24.04
	Bundle string // the directory in the bucket with everything that a VM installs
	DiskGB int
	// MinBalance is the balance of the account below which no VM is created.
	MinBalance float64
	// GuardWithin is how old the last sign of the guard may be when a VM is created. 0: a guard is not needed.
	GuardWithin time.Duration
	// SpotMinCommitment pays for 10 minutes at least, in which a Spot VM is not taken back.
	SpotMinCommitment bool
	// MaxRunTime is the longest of all VMs. It counts for one that does not say when its end is.
	MaxRunTime time.Duration
}

// The two objects of the bundle. The VM fetches the large one while it installs the other.
const (
	tools    = "tools.tar"
	jobImage = "job-image.tar.zst"
)

// Verda is a cloud.Provider.
type Verda struct {
	settings Settings
	api      *api
	bucket   *bucket.Bucket
	log      *slog.Logger

	mu       sync.Mutex
	made     map[string]*known    // by name, those that this program created
	alive    map[string]time.Time // those without a known end, and when they were last in a list
	asked    bool                 // the notes of earlier controllers were read
	wrote    time.Time            // the last sign that a controller watches
	cleaned  time.Time
	afforded time.Time // when the balance was enough
	guarded  time.Time // the last sign of the guard that was read

	keyMu sync.Mutex // also held while the key is looked for, so that there is one
	keyID string
}

// known is an instance that Create made.
type known struct {
	id    string    // empty if the answer to the order was lost, so that it may exist or not
	ready time.Time // when Create was done with it, also without success
	shown bool      // Verda has said something about it, so it does not show up later
}

var (
	_ cloud.Provider = (*Verda)(nil)
	_ cloud.Pricer   = (*Verda)(nil)
	_ cloud.Slow     = (*Verda)(nil)
)

// New returns the provider. The base is API, except in tests.
func New(s Settings, base string, client *http.Client, secret Secret, b *bucket.Bucket, log *slog.Logger) *Verda {
	return &Verda{
		settings: s, api: &api{base: base, http: client, secret: secret}, bucket: b, log: log.With("cloud", "verda"),
		made: map[string]*known{}, alive: map[string]time.Time{},
	}
}

// StartTime is part of cloud.Slow.
func (v *Verda) StartTime() time.Duration { return startTime }

func (v *Verda) mail(vm, object string) string {
	return v.settings.Fleet + "/mail/" + vm + "/" + object + ".json"
}

func (v *Verda) guardKey() string { return v.settings.Fleet + "/guard.json" }
func (v *Verda) seenKey() string  { return v.settings.Fleet + "/seen.json" }

// phase is what the status of an instance means for the fleet.
type phase int

const (
	starting phase = iota
	running
	stopped // it still costs
	gone
)

func (i instance) phase() phase {
	switch i.Status {
	case "running":
		return running
	case "offline", "error", "installation_failed", "no_capacity", "notfound", "deleting":
		return stopped
	case "discontinued", "deleted":
		return gone
	}
	return starting // also "unknown": the end of a VM must be certain
}

// Create returns when the VM runs. It installs itself after that.
func (v *Verda) Create(ctx context.Context, spec cloud.Spec) error {
	if err := v.create(ctx, spec); err != nil {
		return fmt.Errorf("create %s: %w", spec.Name, err)
	}
	return nil
}

func (v *Verda) create(ctx context.Context, spec cloud.Spec) error {
	order, err := v.prepare(ctx, spec)
	if err != nil {
		return fmt.Errorf("%w: %w", cloud.ErrNotCreated, err)
	}
	id, err := v.api.create(ctx, order)
	if err != nil {
		switch s := status(err); {
		case s == http.StatusBadRequest || s == http.StatusNotFound:
			v.forgetSSHKey()
			return fmt.Errorf("%w: %w", cloud.ErrNotCreated, err)
		case s == http.StatusServiceUnavailable:
			return fmt.Errorf("%w: %w", cloud.ErrNoCapacity, err)
		case s == http.StatusTooManyRequests:
			return fmt.Errorf("%w: %w: %w", cloud.ErrNotCreated, cloud.ErrNoCapacity, err)
		case s >= 400 && s < 500 && s != http.StatusRequestTimeout, s == 0 && errors.Is(err, cloud.ErrForbidden):
			return fmt.Errorf("%w: %w", cloud.ErrNotCreated, err)
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		v.made[spec.Name] = &known{ready: time.Now()}
		return err // it may exist
	}
	k := &known{id: id}
	v.mu.Lock()
	v.made[spec.Name] = k
	v.mu.Unlock()
	err = v.started(ctx, k)
	v.mu.Lock()
	defer v.mu.Unlock()
	k.ready = time.Now()
	return err
}

// prepare does everything that comes before the order. After an error there is no VM.
func (v *Verda) prepare(ctx context.Context, spec cloud.Spec) (n newInstance, err error) {
	if err := v.checkGuard(ctx); err != nil {
		return n, err
	}
	if err := v.checkBalance(ctx); err != nil {
		return n, err
	}
	m := spec.Machine
	room, err := v.api.inStock(ctx, m)
	if err != nil {
		return n, fmt.Errorf("stock: %w", err)
	}
	if !room {
		return n, fmt.Errorf("%w: %s is not in stock in %s", cloud.ErrNoCapacity, m.Type, m.Zone)
	}
	for _, part := range []string{tools, jobImage} {
		if ok, err := v.bucket.Exists(ctx, v.settings.Bundle+"/"+part); err != nil {
			return n, fmt.Errorf("bundle: %w", err)
		} else if !ok {
			return n, fmt.Errorf("%s/%s is not in the bucket; without the bundle a VM is of no use", v.settings.Bundle, part)
		}
	}
	key, err := v.sshKey(ctx)
	if err != nil {
		return n, fmt.Errorf("SSH key: %w", err)
	}
	if err := v.bucket.Write(ctx, v.mail(spec.Name, "orders"), spec.Orders); err != nil {
		return n, fmt.Errorf("first orders: %w", err)
	}
	script, err := v.script(ctx, spec)
	if err != nil {
		return n, err
	}
	own := tags{{tagFleet, v.settings.Fleet}}
	n = newInstance{
		Type: m.Type, Image: v.settings.Image, Hostname: spec.Name, Description: "runner-fleet " + v.settings.Fleet, Location: m.Zone,
		Spot: m.Spot, SpotMinCommitment: m.Spot && v.settings.SpotMinCommitment, SSHKeys: []string{key}, StartupScript: script,
		OSVolume: osVolume{Name: spec.Name, Size: v.settings.DiskGB, Tags: own},
		Tags:     append(own[:1:1], tag{tagProfile, spec.Profile}, tag{tagEnd, strconv.FormatInt(time.Now().Add(spec.MaxRunTime).Unix(), 10)}),
	}
	if spec.Variant != "" {
		n.Tags = append(n.Tags, tag{tagVariant, spec.Variant})
	}
	if m.Spot {
		n.OSVolume.OnSpotDiscontinue = "delete_permanently"
	}
	return n, nil
}

// checkGuard refuses to create what nobody would end.
func (v *Verda) checkGuard(ctx context.Context) error {
	within := v.settings.GuardWithin
	if within == 0 {
		return nil
	}
	v.mu.Lock()
	last := v.guarded
	v.mu.Unlock()
	if time.Since(last) > min(askAgain, within) {
		var sign time.Time
		if _, err := v.bucket.Read(ctx, v.guardKey(), &sign); err != nil {
			return fmt.Errorf("the sign of the guard: %w", err)
		}
		last = sign
		v.mu.Lock()
		v.guarded = sign
		v.mu.Unlock()
	}
	switch {
	case last.IsZero():
		return errors.New("the guard has never run, so nobody would end the VM if this controller did not; run \"runner-fleet guard\" regularly elsewhere")
	case time.Since(last) > within:
		return fmt.Errorf("the guard ran last %s ago, more than %s, so nobody would end the VM if this controller did not", time.Since(last).Round(time.Minute), within)
	}
	return nil
}

func (v *Verda) checkBalance(ctx context.Context) error {
	v.mu.Lock()
	fresh := time.Since(v.afforded) < askAgain
	v.mu.Unlock()
	if v.settings.MinBalance <= 0 || fresh {
		return nil
	}
	amount, currency, err := v.api.balance(ctx)
	if err != nil {
		return fmt.Errorf("balance: %w", err)
	}
	if amount < v.settings.MinBalance {
		return fmt.Errorf("the balance is below min_balance, %g %s; at zero Verda ends all VMs", v.settings.MinBalance, currency)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.afforded = time.Now()
	return nil
}

// script is what the VM runs at its first start. It holds the links to its mailbox, which are the only secret on it.
func (v *Verda) script(ctx context.Context, spec cloud.Spec) (string, error) {
	life := min(spec.MaxRunTime+linkSpare, bucket.MostLife)
	var errs [5]error
	var links bucket.Links
	var small, large, log string
	links.Orders, errs[0] = v.bucket.Reads(ctx, v.mail(spec.Name, "orders"), life)
	links.Report, errs[1] = v.bucket.Writes(ctx, v.mail(spec.Name, "report"), life)
	small, errs[2] = v.bucket.Reads(ctx, v.settings.Bundle+"/"+tools, linkSpare)
	large, errs[3] = v.bucket.Reads(ctx, v.settings.Bundle+"/"+jobImage, linkSpare)
	log, errs[4] = v.bucket.Writes(ctx, v.settings.Fleet+"/mail/"+spec.Name+"/install.log", linkSpare)
	if err := errors.Join(errs[:]...); err != nil {
		return "", fmt.Errorf("links: %w", err)
	}
	b, err := json.Marshal(links)
	if err != nil {
		return "", err
	}
	return strings.NewReplacer(
		"@MINUTES@", strconv.Itoa(int(spec.MaxRunTime.Minutes())+1), "@LINKS@", string(b), "@TOOLS@", small, "@IMAGE@", large, "@LOG@", log,
	).Replace(startup), nil
}

// startup is short, because the rest is in the bundle, which can be tested without Verda. Switching the VM off does not end its costs, but the
// guard and the controller delete a VM that is off. After a failure it stays off, because it would never report. The function fetch is explained in
// images/vm/bundle-install.sh.
const startup = `#!/bin/bash
shutdown -P +@MINUTES@
systemctl disable --now ssh.socket ssh.service
rm -f /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys
umask 077
mkdir -p /etc/runner-fleet /var/tmp/runner-fleet
cd /var/tmp/runner-fleet || exit
cat > /etc/runner-fleet/mailbox.json << 'END'
@LINKS@
END
fetch() {
  local try from=- least=5000000
  for try in 1 2 3 4 5 6 7 8; do
    curl -sSf --connect-timeout 5 --speed-limit "$least" --speed-time 5 --continue-at "$from" --output "$2" "$1" && return
    case $? in 22 | 33 | 36) from=0 ;; *) from=- ;; esac # after a refusal from the beginning
    least=$((least / 4 + 1))
    sleep "$try"
  done
  return 1
}
(
  set -euo pipefail
  fetch '@TOOLS@' tools.tar
  tar --extract --file tools.tar --no-same-owner
  ./install.sh '@IMAGE@'
) > /var/log/runner-fleet-install.log 2>&1
result=$?
echo "exit $result after $SECONDS s" >> /var/log/runner-fleet-install.log
curl -sS --retry 2 --max-time 30 --upload-file /var/log/runner-fleet-install.log '@LOG@'
[ "$result" = 0 ] || shutdown -P now
`

// started waits until a VM runs.
func (v *Verda) started(ctx context.Context, k *known) error {
	for began := time.Now(); ; {
		i, err := v.ask(ctx, k)
		switch {
		case status(err) == http.StatusNotFound && time.Since(began) < lag, status(err) == http.StatusTooManyRequests:
		case err != nil:
			return err
		case i.phase() == running:
			return nil
		case i.phase() != starting:
			why := fmt.Errorf("Verda says: %s", i.Status) //nolint:revive,staticcheck // a name
			if i.Status == "no_capacity" || i.phase() == gone {
				return fmt.Errorf("%w: %w", cloud.ErrNoCapacity, why)
			}
			return why
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// ask asks for one instance by its id.
func (v *Verda) ask(ctx context.Context, k *known) (instance, error) {
	i, err := v.api.instance(ctx, k.id)
	if err == nil {
		v.mu.Lock()
		defer v.mu.Unlock()
		k.shown = true
	}
	return i, err
}

// own lists the instances of the fleet that exist.
func (v *Verda) own(ctx context.Context) (own []instance, err error) {
	all, err := v.api.instances(ctx)
	for _, i := range all {
		if i.Tags.get(tagFleet) == v.settings.Fleet && i.phase() != gone {
			own = append(own, i)
		}
	}
	return own, err
}

// find returns an instance, or nil if there is none.
func (v *Verda) find(ctx context.Context, name string) (*instance, error) {
	v.mu.Lock()
	k := v.made[name]
	v.mu.Unlock()
	if k != nil && k.id != "" {
		i, err := v.ask(ctx, k)
		if status(err) != http.StatusNotFound {
			if err != nil {
				return nil, err
			}
			if i.phase() == gone {
				return nil, nil
			}
			return &i, nil
		}
	}
	own, err := v.own(ctx)
	if err != nil {
		return nil, err
	}
	for _, i := range own {
		if i.Hostname == name {
			if k != nil {
				v.mu.Lock()
				v.made[name] = &known{id: i.ID, ready: k.ready, shown: true}
				v.mu.Unlock()
			}
			return &i, nil
		}
	}
	return nil, nil
}

// Delete deletes a VM and its disk for ever.
func (v *Verda) Delete(ctx context.Context, vm cloud.Ref) error {
	i, err := v.find(ctx, vm.Name)
	if err == nil && i != nil {
		err = v.end(ctx, *i)
	}
	if err != nil {
		return fmt.Errorf("delete %s: %w", vm, err)
	}
	return nil
}

// end deletes an instance. That it was ordered is written down first, because Verda does not tell it from one that it took back. If that fails the
// instance is deleted all the same: it costs money.
func (v *Verda) end(ctx context.Context, i instance) error {
	if err := v.bucket.NoteOnce(ctx, i.Hostname, bucket.Deleted, time.Now()); err != nil {
		v.log.Warn("not written down that a VM is deleted; a later controller may think that Verda took it back", "vm", i.Hostname, "error", err)
	}
	return v.api.deleteInstance(ctx, i)
}

// List also writes down which VMs exist and which have ended, because Verda does not say when and why. Now and then it cleans up.
func (v *Verda) List(ctx context.Context) ([]cloud.VM, error) {
	began := time.Now()
	own, err := v.own(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	if err := v.remember(ctx); err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	var vms []cloud.VM
	seen := map[string]bool{}
	for _, i := range own {
		seen[i.Hostname] = true
		vm := cloud.VM{
			Ref: cloud.Ref{Zone: i.Location, Name: i.Hostname}, Profile: i.Tags.get(tagProfile), Variant: i.Tags.get(tagVariant),
			Type: i.Type, Spot: i.Spot, Created: i.Created, Stopped: i.phase() == stopped,
		}
		if err := v.bucket.Note(ctx, vm.Name, bucket.From, i.Created); err != nil {
			return nil, fmt.Errorf("list: %s: %w", vm.Name, err)
		}
		if _, err := v.bucket.Read(ctx, v.mail(vm.Name, "orders"), &vm.Orders); err != nil {
			return nil, fmt.Errorf("list: orders of %s: %w", vm.Name, err)
		}
		vms = append(vms, vm)
	}
	if err := v.missing(ctx, seen, began); err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	v.mu.Lock()
	for name := range seen {
		v.alive[name] = began
	}
	sign, clean := began.Sub(v.wrote) >= seenEvery, began.Sub(v.cleaned) >= cleanEvery
	if clean {
		v.cleaned = began
	}
	v.mu.Unlock()
	if sign {
		if err := v.bucket.Write(ctx, v.seenKey(), began.UTC()); err != nil {
			return nil, fmt.Errorf("list: %w", err)
		}
		v.mu.Lock()
		v.wrote = began
		v.mu.Unlock()
	}
	if clean {
		if err := v.clean(ctx, own, false); err != nil {
			v.log.Error("not everything is cleaned up", "error", err)
		}
	}
	return vms, nil
}

// remember reads once which VMs earlier controllers have seen without an end.
func (v *Verda) remember(ctx context.Context) error {
	v.mu.Lock()
	asked := v.asked
	v.mu.Unlock()
	if asked {
		return nil
	}
	var seen time.Time
	if _, err := v.bucket.Read(ctx, v.seenKey(), &seen); err != nil {
		return err
	}
	open := map[string]time.Time{}
	ended := map[string]bool{}
	err := v.bucket.Notes(ctx, func(vm, what string, at time.Time) {
		switch what {
		case bucket.From:
			if at.Before(seen) {
				at = seen
			}
			open[vm] = at
		case bucket.Until:
			ended[vm] = true
		}
	})
	if err != nil {
		return err
	}
	maps.DeleteFunc(open, func(vm string, _ time.Time) bool { return ended[vm] })
	v.mu.Lock()
	defer v.mu.Unlock()
	maps.Copy(v.alive, open)
	v.asked = true
	return nil
}

// missing looks after the VMs that are not in a list any more.
func (v *Verda) missing(ctx context.Context, seen map[string]bool, began time.Time) error {
	unseen, ended := map[string]*known{}, map[string]time.Time{}
	v.mu.Lock()
	for name, k := range v.made {
		if !seen[name] && !k.ready.IsZero() && k.ready.Before(began) {
			unseen[name] = k
		}
	}
	for name, last := range v.alive {
		if k := v.made[name]; !seen[name] && (k == nil || !k.ready.IsZero()) {
			ended[name] = last
		}
	}
	v.mu.Unlock()
	for name, k := range unseen {
		if k.id != "" {
			i, err := v.ask(ctx, k)
			if status(err) != http.StatusNotFound && err != nil {
				return err
			}
			if err == nil && i.phase() != gone {
				return fmt.Errorf("the VM %s is missing in it, but it exists", name)
			}
		}
		v.mu.Lock()
		shown := k.shown
		v.mu.Unlock()
		if !shown && began.Sub(k.ready) < lag {
			return fmt.Errorf("the VM %s is missing in it, but may still show up", name)
		}
	}
	if len(ended) > 0 {
		deleted := map[string]bool{} // also by the guard
		if err := v.bucket.Notes(ctx, func(vm, what string, _ time.Time) { deleted[vm] = deleted[vm] || what == bucket.Deleted }); err != nil {
			return err
		}
		for name, last := range ended {
			if !deleted[name] {
				// Verda has taken it back, or somebody has removed it by hand. Its jobs are lost either way. The time is that of the last look,
				// because a job that failed after it may have been lost.
				if err := v.bucket.NoteOnce(ctx, name, bucket.Taken, last); err != nil {
					return err
				}
			}
			if err := v.bucket.Note(ctx, name, bucket.Until, began); err != nil {
				return err
			}
			// The configurations of its runners are of no use any more.
			if err := v.bucket.Remove(ctx, v.mail(name, "orders")); err != nil {
				return err
			}
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for name := range unseen {
		delete(v.made, name)
	}
	for name := range ended {
		delete(v.alive, name)
	}
	return nil
}

// Taken reads what List has written down.
func (v *Verda) Taken(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	return v.bucket.Taken(ctx, since)
}

// Lives reads what List has written down.
func (v *Verda) Lives(ctx context.Context) (map[string]cloud.Life, time.Time, error) {
	return v.bucket.Lives(ctx)
}

// Send replaces the orders.
func (v *Verda) Send(ctx context.Context, vm cloud.Ref, orders cloud.Orders) error {
	if err := v.bucket.Write(ctx, v.mail(vm.Name, "orders"), orders); err != nil {
		return fmt.Errorf("orders for %s: %w", vm, err)
	}
	return nil
}

// Report reads what the agent wrote last.
func (v *Verda) Report(ctx context.Context, vm cloud.Ref) (*cloud.Report, error) {
	var r cloud.Report
	found, err := v.bucket.Read(ctx, v.mail(vm.Name, "report"), &r)
	if err != nil {
		return nil, fmt.Errorf("report of %s: %w", vm, err)
	}
	if !found {
		return nil, nil
	}
	return &r, nil
}
