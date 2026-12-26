package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	//go:embed agent.py
	agentSource string
	//go:embed startup.sh
	startupScript string
)

const (
	runnerVersion = "2.339.1"
	runnerSHA256  = "54f810059f43463d2caf9d57fec2fc04fab8f57fd207c6d77be57ff7f07ba11f"
)

// orders is everything the agent should know, always in full: the last one wins.
type orders struct {
	Seq         int               `json:"seq"`
	Runners     map[string]string `json:"runners"` // name -> one-job configuration, a secret
	Kill        []string          `json:"kill,omitempty"`
	Interrupt   []string          `json:"interrupt,omitempty"`
	Release     bool              `json:"release,omitempty"`
	ReportSize  int               `json:"report_size,omitempty"`
	ReportAfter float64           `json:"report_after,omitempty"` // seconds
	Pad         string            `json:"pad,omitempty"`
}

type report struct {
	Seq      int               `json:"seq"`
	Received float64           `json:"received"` // the VM's clock, Unix seconds
	Written  float64           `json:"written"`
	Ready    bool              `json:"ready"`
	Runners  map[string]string `json:"runners"`
	Refused  string            `json:"refused"`
	Pad      string            `json:"pad"`
}

// mailbox writes the orders into the VM's metadata and reads the reports from its guest attributes.
type mailbox struct {
	cloud *compute
	rec   *recorder
	// queries allowed per window; Google documents 10 per minute and VM
	perWindow int
	window    time.Duration

	mu     sync.Mutex
	orders orders
	seq    int // never used twice: a sending that broke off may have arrived, and the agent ignores what it has seen

	qmu     sync.Mutex
	queries []time.Time
}

func (m *mailbox) items(o orders) ([]metadataItem, error) {
	b, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	return []metadataItem{
		{"enable-guest-attributes", "TRUE"},
		{"startup-script", startupScript},
		{"agent", agentSource},
		{"runner-version", runnerVersion},
		{"runner-sha256", runnerSHA256},
		{"orders", string(b)},
	}, nil
}

type sending struct {
	seq      int
	started  time.Time     // before the first call
	set      time.Time     // just before setMetadata
	accepted time.Duration // the whole sending, until the operation was done
}

// send changes the orders and writes them. A change that Google refuses is undone.
func (m *mailbox) send(ctx context.Context, change func(*orders)) (sending, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.orders
	next.Runners = maps.Clone(m.orders.Runners)
	next.Kill = slices.Clone(m.orders.Kill)
	next.Interrupt = slices.Clone(m.orders.Interrupt)
	next.Pad, next.ReportSize, next.ReportAfter = "", 0, 0
	m.seq++
	next.Seq = m.seq
	change(&next)

	s := sending{seq: next.Seq, started: time.Now()}
	items, err := m.items(next)
	if err != nil {
		return s, err
	}
	vm, err := m.cloud.get(ctx) // for the fingerprint, without which Google refuses the change
	if err != nil {
		return s, err
	}
	s.set = time.Now()
	if err := m.cloud.setMetadata(ctx, metadata{vm.Metadata.Fingerprint, items}); err != nil {
		return s, fmt.Errorf("set metadata: %w", err)
	}
	s.accepted = time.Since(s.started)
	m.orders = next
	return s, nil
}

// read asks for the report, but never more often than Google allows. It first waits until spare further queries fit too.
func (m *mailbox) read(ctx context.Context, spare int) (*report, error) {
	m.qmu.Lock()
	defer m.qmu.Unlock()
	for {
		now := time.Now()
		m.queries = slices.DeleteFunc(m.queries, func(t time.Time) bool { return now.Sub(t) > m.window })
		if len(m.queries)+spare < m.perWindow {
			break
		}
		if err := sleep(ctx, m.window/200); err != nil {
			return nil, err
		}
	}
	m.queries = append(m.queries, time.Now())
	return m.cloud.report(ctx)
}

// waitFor reads reports until one fits.
func (m *mailbox) waitFor(ctx context.Context, every time.Duration, ok func(*report) bool) (*report, error) {
	for {
		r, err := m.read(ctx, 0)
		if err != nil {
			return nil, err
		}
		if r != nil && ok(r) {
			return r, nil
		}
		if err := sleep(ctx, every); err != nil {
			return nil, err
		}
	}
}

func unix(f float64) time.Time { return time.UnixMicro(int64(f * 1e6)) }

// trialMailbox measures the delay of both directions.
func (t *trial) trialMailbox(ctx context.Context) error {
	var toVM, sent, fromVM, round []time.Duration
	for range t.rounds {
		// Leave room for the queries of this round, so that our own limit does not count as Google's delay.
		if _, err := t.mail.read(ctx, 4); err != nil {
			return err
		}
		s, err := t.mail.send(ctx, func(*orders) {})
		if err != nil {
			return err
		}
		r, err := t.mail.waitFor(ctx, t.scaled(time.Second), func(r *report) bool { return r.Seq >= s.seq })
		if err != nil {
			return err
		}
		now := time.Now()
		if r.Seq > s.seq {
			continue // somebody else's orders came in between; the times do not belong together
		}
		toVM = append(toVM, unix(r.Received).Sub(s.set))
		sent = append(sent, s.accepted)
		fromVM = append(fromVM, now.Sub(unix(r.Written)))
		round = append(round, now.Sub(s.started))
		t.rec.event("mailbox-round", fields{
			"seq": s.seq, "to_vm_s": seconds(toVM[len(toVM)-1]), "sending_s": seconds(s.accepted),
			"from_vm_s": seconds(fromVM[len(fromVM)-1]), "round_s": seconds(round[len(round)-1]),
		})
	}
	t.rec.result("mailbox", fields{
		"to_vm":           spreadOf(toVM),
		"sending":         spreadOf(sent),
		"from_vm":         spreadOf(fromVM), // read once a second, so up to one second too high
		"round":           spreadOf(round),
		"clocks_compared": "to_vm and from_vm use the clocks of two machines; round uses one",
	})
	return nil
}

// trialReports measures the way back alone. The agent writes its report only when the sending is over, because otherwise
// the wait for Google's operation would count as delay of the report.
func (t *trial) trialReports(ctx context.Context) error {
	var fromVM []time.Duration
	pause := t.scaled(12 * time.Second)
	for range max(3, t.rounds/4) {
		if _, err := t.mail.read(ctx, 5); err != nil {
			return err
		}
		s, err := t.mail.send(ctx, func(o *orders) { o.ReportAfter = pause.Seconds() })
		if err != nil {
			return err
		}
		if err := sleep(ctx, time.Until(s.set.Add(pause+t.scaled(500*time.Millisecond)))); err != nil {
			return err
		}
		r, err := t.mail.waitFor(ctx, t.scaled(400*time.Millisecond), func(r *report) bool { return r.Seq >= s.seq })
		if err != nil {
			return err
		}
		fromVM = append(fromVM, time.Since(unix(r.Written)))
		t.rec.event("report-round", fields{"seq": s.seq, "from_vm_s": seconds(fromVM[len(fromVM)-1])})
	}
	t.rec.result("reports", spreadOf(fromVM))
	return nil
}

// trialSizes tries the largest message in each direction and one byte more. No other orders may be under way, because a
// newer report replaces the large one.
func (t *trial) trialSizes(ctx context.Context) error {
	const limit = 256 * 1024
	sizes := fields{}
	for _, size := range []int{limit, limit + 1} {
		s, err := t.mail.send(ctx, func(o *orders) {
			o.Pad = "x"
			b, _ := json.Marshal(o)
			o.Pad = strings.Repeat("x", size-len(b)+1)
		})
		key := fmt.Sprintf("orders_%d_bytes", size)
		if err != nil {
			sizes[key] = "refused: " + err.Error()
			continue
		}
		r, err := t.mail.waitFor(ctx, t.scaled(time.Second), func(r *report) bool { return r.Seq >= s.seq })
		if err != nil {
			return err
		}
		sizes[key] = fields{"to_vm_s": seconds(unix(r.Received).Sub(s.set))}
	}
	for _, size := range []int{limit, limit + 1} {
		s, err := t.mail.send(ctx, func(o *orders) { o.ReportSize = size })
		if err != nil {
			return err
		}
		// A refused report never arrives, so the next small one tells about it.
		if err := sleep(ctx, t.scaled(5*time.Second)); err != nil {
			return err
		}
		big, err := t.mail.read(ctx, 0)
		if err != nil {
			return err
		}
		if _, err := t.mail.send(ctx, func(*orders) {}); err != nil {
			return err
		}
		next, err := t.mail.waitFor(ctx, t.scaled(time.Second), func(r *report) bool { return r.Seq > s.seq })
		if err != nil {
			return err
		}
		switch key := fmt.Sprintf("report_%d_bytes", size); {
		case next.Refused != "":
			sizes[key] = "refused: " + next.Refused
		case big != nil && big.Pad != "":
			sizes[key] = "arrived"
		default:
			sizes[key] = "neither arrived nor refused"
		}
	}
	t.rec.result("mailbox_sizes", sizes)
	return nil
}
