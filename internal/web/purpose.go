package web

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/michalwy/runner-fleet/internal/status"
)

// purpose says in a list what a job runs for.
type purpose struct{ Text, Title, Link string }

// purposeOf returns an empty one if nothing is known. The address is that of the run.
func purposeOf(t status.Trigger, run string) purpose {
	repository, _, known := strings.Cut(run, "/actions/runs/")
	on := func(text string) string {
		if t.Branch == "" {
			return text
		}
		return text + " on " + t.Branch
	}
	switch {
	case t.ForPR() && t.PR != 0:
		p := purpose{Text: fmt.Sprintf("PR %d", t.PR), Title: fmt.Sprintf("Pull request %d", t.PR)}
		if t.Event == "merge_group" {
			p.Title += " in the merge queue"
			if t.Branch != "" {
				p.Title += " of " + t.Branch
			}
		} else if t.Branch != "" {
			p.Title += " from " + t.Branch
		}
		if known {
			p.Link = fmt.Sprintf("%s/pull/%d", repository, t.PR)
		}
		return p
	case t.ForPR():
		p := purpose{Text: "PR", Title: "A pull request. GitHub did not say its number"}
		if t.Branch != "" {
			p.Title = "A pull request from " + t.Branch + ". GitHub did not say its number, so the link searches for it"
			if known {
				p.Link = repository + "/pulls?" + url.Values{"q": {"is:pr head:" + t.Branch}}.Encode()
			}
		}
		return p
	case t.Event == "push" && t.Branch != "":
		return purpose{Text: t.Branch, Title: "Push to " + t.Branch}
	case t.Event == "schedule":
		return purpose{Text: "schedule", Title: on("By schedule")}
	case t.Event == "workflow_dispatch":
		return purpose{Text: "manual", Title: on("Started by hand")}
	case t.Event != "":
		text := strings.ReplaceAll(t.Event, "_", " ")
		return purpose{Text: text, Title: on("Event " + text)}
	}
	return purpose{}
}
