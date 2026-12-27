// Package cloud describes what runner-fleet needs from a cloud, and the messages between the controller and the agents.
package cloud

import (
	"context"
	"errors"
	"time"
)

// Provider is one cloud. Every VM that it creates carries the label of the fleet, and it touches no other VM.
type Provider interface {
	// Create returns when the VM is running. After an error the VM may still exist.
	Create(ctx context.Context, spec Spec) error
	// Delete returns when the cloud has accepted it. The VM stays in the list until it is gone. No error if there is none.
	Delete(ctx context.Context, vm Ref) error
	// List returns every VM with the label of the fleet, in every state.
	List(ctx context.Context) ([]VM, error)
	// Send replaces the orders of a VM.
	Send(ctx context.Context, vm Ref, orders Orders) error
	// Report reads what the agent wrote last, or nil if it has not written anything.
	Report(ctx context.Context, vm Ref) (*Report, error)
	// Taken names the VMs that the cloud took back since then, and when. There may be some of other fleets.
	Taken(ctx context.Context, since time.Time) (map[string]time.Time, error)
	// Lives returns the VMs that were created or deleted, by name, also those that are gone. There may be some of other fleets. The cloud
	// forgets old ones: only what happened after since is complete.
	Lives(ctx context.Context) (lives map[string]Life, since time.Time, err error)
}

// Pricer is a Provider that knows what its Spot VMs cost now.
type Pricer interface {
	// SpotPrices returns the prices in USD for one hour of a machine. Those that it could not read are missing, and the error says why.
	SpotPrices(ctx context.Context, kinds []Kind) (map[Kind]Price, error)
}

// Price is what a Spot VM costs.
type Price struct {
	USD   float64
	Since time.Time // when the cloud set it, zero if it does not say
}

// Historian is a Pricer that also knows what its Spot VMs cost before.
type Historian interface {
	// SpotHistory returns the changes of the prices since a time, and the price at that time, in any order. Those that it could not read are missing, and
	// the error says why.
	SpotHistory(ctx context.Context, kinds []Kind, since time.Time) (map[Kind][]Change, error)
}

// Change is a price that holds until the next one.
type Change struct {
	At  time.Time
	USD float64
}

// Slow is a Provider whose VMs need longer than usual until their agents report.
type Slow interface{ StartTime() time.Duration }

// Kind is what a price depends on.
type Kind struct{ Type, Zone string }

var (
	// ErrNoCapacity means that the cloud has no room for this VM now, or that a quota is used up: try the next candidate.
	ErrNoCapacity = errors.New("no capacity")
	// ErrNotCreated means that the cloud was not even asked for the VM, for example without a valid key, so nothing can be left of it.
	ErrNotCreated = errors.New("not asked for")
	// ErrNotFound means that the VM is gone.
	ErrNotFound = errors.New("no such VM")
	// ErrForbidden means that the controller lacks a permission.
	ErrForbidden = errors.New("not allowed")
)

// MissingPermission is an ErrForbidden that says which permission it is.
type MissingPermission struct {
	Permission string
	Err        error // the answer of the cloud
}

func (e *MissingPermission) Error() string {
	return "it needs the permission " + e.Permission + ": " + e.Err.Error()
}

// Unwrap makes it an ErrForbidden.
func (e *MissingPermission) Unwrap() []error { return []error{ErrForbidden, e.Err} }

// Ref finds a VM.
type Ref struct{ Zone, Name string }

func (r Ref) String() string { return r.Zone + "/" + r.Name }

// Life is when a VM existed. A zero time means that the cloud does not know it, or that the VM still exists.
type Life struct{ From, Until time.Time }

// Machine is what a candidate of a profile asks for.
type Machine struct {
	Cloud    string // the name of its provider in the configuration, like google
	Type     string
	Zone     string
	Spot     bool
	DiskType string
}

// Spec describes a new VM.
type Spec struct {
	Name    string
	Profile string
	Variant string // of the profile, or nothing
	Machine Machine
	// MaxRunTime is when the cloud itself deletes the VM, whatever happened to the controller.
	MaxRunTime time.Duration
	Orders     Orders
}

// VM is a VM as the cloud knows it.
type VM struct {
	Ref
	Profile string
	Variant string
	Type    string // of the machine
	Spot    bool
	Created time.Time
	// Stopped means that nothing runs on it any more, or not for long. It never comes back.
	Stopped bool
	Orders  Orders // the last ones that arrived
}

// Orders are everything that the agent should know, always complete: the last ones win. They are also the memory of the
// controller, which reads them back after a restart.
type Orders struct {
	Seq    int64     `json:"seq"` // never used twice
	Limits JobLimits `json:"limits"`
	// Slots is how many runners the VM was made for. The agent does not need it. 0: from a version that did not write it.
	Slots int `json:"slots,omitempty"`
	// Used means that the VM had a runner that is not in the orders any more. The agent does not need it either.
	Used    bool     `json:"used,omitempty"`
	Runners []Runner `json:"runners"`
}

// JobLimits are what each runner may use, in bytes.
type JobLimits struct {
	Memory int64 `json:"memory"`
	// DockerMemory is the part of the memory that holds the data of the job's Docker. With 0 the data is on the disk of the VM.
	DockerMemory int64 `json:"docker_memory,omitempty"`
}

// Runner is one that should exist. The agent starts it once, and stops it when it is not in the orders any more.
type Runner struct {
	Name string `json:"name"`
	// Repository is whose jobs it takes. The agent does not need it.
	Repository string    `json:"repository"`
	ID         int64     `json:"id"`      // at GitHub
	Config     string    `json:"config"`  // good for one job; a secret
	Started    time.Time `json:"started"` // ordered
}

// Report is what the agent says about its VM.
type Report struct {
	Seq       int64             `json:"seq"`     // of the last orders that it has carried out
	Runners   map[string]Status `json:"runners"` // those of its orders, by name
	IdleSince time.Time         `json:"idle_since"`
	Broken    string            `json:"broken,omitempty"`    // why it can run no more jobs
	Preempted bool              `json:"preempted,omitempty"` // the cloud takes the VM back
}

// Status is what a runner does.
type Status string

// A runner goes through these in this order.
const (
	Waiting Status = "waiting" // for a job, or it still starts
	Busy    Status = "busy"
	Done    Status = "done"
)
