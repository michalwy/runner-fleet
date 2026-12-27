package status

import (
	"cmp"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Trigger is what a workflow run is for.
type Trigger struct {
	Event  string `json:"event,omitempty"`        // as GitHub calls it, such as push
	Branch string `json:"branch,omitempty"`       // or the tag; that of a pull request is the one that it brings
	PR     int    `json:"pull_request,omitempty"` // its number; 0 if there is none or if GitHub did not say it
}

// Or completes what is not known. All of it is about the same run.
func (t Trigger) Or(o Trigger) Trigger {
	return Trigger{cmp.Or(t.Event, o.Event), cmp.Or(t.Branch, o.Branch), cmp.Or(t.PR, o.PR)}
}

// ForPR tells whether the run is for a pull request, also if nobody knows which.
func (t Trigger) ForPR() bool {
	return strings.HasPrefix(t.Event, "pull_request") || t.Event == mergeGroup
}

const mergeGroup = "merge_group"

// queued is the branch that GitHub makes for a pull request in a merge queue.
var queued = regexp.MustCompile(`^gh-readonly-queue/(.+)/pr-([0-9]+)-[0-9a-f]+$`)

// TriggerOf is one with a branch as GitHub names it.
func TriggerOf(event, branch string) Trigger {
	t := Trigger{Event: event, Branch: branch}
	if m := queued.FindStringSubmatch(branch); m != nil && event == mergeGroup {
		t.Branch = m[1]
		t.PR, _ = strconv.Atoi(m[2])
	}
	return t
}

// Triggers remembers them by the address of the run.
type Triggers struct{ known map[string]seenTrigger }

type seenTrigger struct {
	Trigger
	at time.Time
}

// Learn adds what is known now to what was known before.
func (t *Triggers) Learn(run string, trigger Trigger, now time.Time) {
	if run == "" || trigger == (Trigger{}) {
		return
	}
	if t.known == nil {
		t.known = map[string]seenTrigger{}
	}
	before, old := t.known[run]
	t.known[run] = seenTrigger{trigger.Or(before.Trigger), now}
	if old {
		return
	}
	for name, one := range t.known {
		if now.Sub(one.at) >= 2*Remembered {
			delete(t.known, name)
		}
	}
}

// Of returns what is known of a run.
func (t *Triggers) Of(run string) Trigger { return t.known[run].Trigger }
