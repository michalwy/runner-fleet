package config

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Route sends jobs to a place with room: the fleet, or runners of somebody else. A workflow has to ask for it with a job of its own, which the
// controller answers.
type Route struct {
	Label  string          `yaml:"label"` // in runs-on of the job that asks
	Limits []RouteLimit    `yaml:"limits"`
	Kinds  map[string]Kind `yaml:"kinds"` // of jobs
}

// Kind is a kind of job. In the file it is a list of places, or a mapping if it has more than these.
type Kind struct {
	Places       Ways     `yaml:"places"`       // in order
	Repositories []string `yaml:"repositories"` // whose workflows may ask with it; nil: those of all that have route: true
}

// UnmarshalYAML reads either.
func (k *Kind) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return n.Load(&k.Places, yaml.WithKnownFields())
	}
	type plain Kind
	if err := n.Load((*plain)(k), yaml.WithKnownFields()); err != nil {
		return err
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == "repositories" && len(k.Repositories) == 0 { // it must not open the kind to all
			return fmt.Errorf("line %d: repositories is empty; leave it out if all may use this kind of job", n.Content[i].Line)
		}
	}
	return nil
}

// For tells whether workflows of a repository may ask with this kind.
func (k Kind) For(repository string) bool {
	return k.Repositories == nil || slices.Contains(k.Repositories, repository)
}

// Target is a place that jobs can be sent to. Exactly one is set.
type Target struct {
	Place   string `yaml:"place"`   // as in elsewhere.places, or GitHub
	Profile string `yaml:"profile"` // of the fleet
}

// RouteLimit is how much may be sent to a place. 0 means that there is no such limit.
type RouteLimit struct {
	Target     `yaml:",inline"`
	MaxMinutes int `yaml:"max_minutes_per_month"` // of all jobs there, whoever sent them; the month is that of UTC
	MaxJobs    int `yaml:"max_jobs"`              // at once, those that wait there included
}

// Way is a place for a kind of job.
type Way struct {
	Target `yaml:",inline"`
	RunsOn string `yaml:"runs_on"` // the label there; for a profile it is the name of that
	Paid   bool   `yaml:"paid"`    // jobs of this kind go there also when its limits are reached, so they may cost money
	Step   int    `yaml:"-"`       // the position in the order, from 0; places with the same one share the jobs
}

// Ways are the places of a kind of job. In the file each position in the order is a place, or a list of places that share the jobs.
type Ways []Way

// UnmarshalYAML reads either.
func (w *Ways) UnmarshalYAML(n *yaml.Node) error {
	var steps []step
	if err := n.Load(&steps, yaml.WithKnownFields()); err != nil {
		return err
	}
	*w = nil
	for i, s := range steps {
		if len(s) == 0 {
			return fmt.Errorf("line %d: a position in the order has no place", n.Line)
		}
		for _, way := range s {
			way.Step = i
			*w = append(*w, way)
		}
	}
	return nil
}

type step []Way

func (s *step) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		return n.Load((*[]Way)(s), yaml.WithKnownFields())
	}
	*s = make(step, 1)
	return n.Load(&(*s)[0], yaml.WithKnownFields())
}

// last tells whether a place is in the last position of the order.
func (w Ways) last(i int) bool { return w[i].Step == w[len(w)-1].Step }

// shared tells whether another place has the same position in the order.
func (w Ways) shared(i int) bool {
	return i > 0 && w[i-1].Step == w[i].Step || i+1 < len(w) && w[i+1].Step == w[i].Step
}

// Label is what the job gets in runs-on.
func (w Way) Label() string {
	if w.Profile != "" {
		return w.Profile
	}
	return w.RunsOn
}

// Hosted are the labels of GitHub's own runners. A larger one has a name that somebody gave it.
var Hosted = []string{"ubuntu-*", "windows-*", "macos-*"}

func (c *Config) checkRoute(k *checker) {
	r := c.Route
	if r == nil {
		for i, repo := range c.Repositories {
			k.that(!repo.Route, "repositories[%d].route: it needs route", i)
		}
		return
	}
	k.that(profileName.MatchString(r.Label), "route.label: need a label of lowercase letters, digits and dashes, at most 40 long")
	_, taken := c.Profiles[r.Label]
	k.that(!taken, "route.label: %q is a profile, whose jobs need a VM", r.Label)
	limited, minutes := map[Target]bool{}, map[Target]bool{}
	for i, l := range r.Limits {
		at := fmt.Sprintf("route.limits[%d]", i)
		c.checkTarget(k, at, l.Target)
		_, twice := limited[l.Target]
		k.that(!twice, "%s: it is there twice", at)
		limited[l.Target] = true
		minutes[l.Target] = minutes[l.Target] || l.MaxMinutes > 0
		k.that(l.MaxMinutes >= 0 && l.MaxJobs >= 0 && l.MaxMinutes+l.MaxJobs > 0, "%s: need max_minutes_per_month, max_jobs or both, above 0", at)
		k.that(l.Profile == "" || l.MaxMinutes == 0, "%s.max_minutes_per_month: only for a place; limits has those of the fleet", at)
		k.that(l.Place == "" || c.Elsewhere != nil, "%s: it needs elsewhere, which counts the jobs there", at)
		k.that(l.MaxMinutes == 0 || c.History != nil, "%s.max_minutes_per_month: it needs history, where the minutes of the month are kept", at)
	}
	k.that(len(r.Kinds) > 0, "route.kinds: need at least one")
	for _, name := range slices.Sorted(maps.Keys(r.Kinds)) {
		at := "route.kinds." + name
		k.that(profileName.MatchString(name), "%s: need a name of lowercase letters, digits and dashes, at most 40 long", at)
		for _, one := range r.Kinds[name].Repositories {
			k.that(slices.ContainsFunc(c.Repositories, func(r Repository) bool { return r.Name == one && r.Route }), "%s.repositories: %q is not one of repositories with route: true", at, one)
		}
		ways := r.Kinds[name].Places
		k.that(len(ways) > 0, "%s: need at least one place", at)
		end := false // whether jobs can always go to the last position
		for i, w := range ways {
			end = end || ways.last(i) && (w.Paid || !limited[w.Target])
			at := fmt.Sprintf("%s[%d]", at, i)
			c.checkTarget(k, at, w.Target)
			k.that(!ways.shared(i) || limited[w.Target], "%s: places that share the jobs need a limit each, because the one that has used less of its limit gets the next job", at)
			if w.Paid {
				k.that(w.Profile == "", "%s.paid: only for a place; the fleet has no free minutes", at)
				k.that(w.Profile != "" || minutes[w.Target], "%s.paid: it needs max_minutes_per_month for %s in route.limits; without that jobs go there anyway", at, w.Place)
				k.that(ways.last(i), "%s.paid: only in the last position, because no job would get to those behind it", at)
			}
			if w.Profile != "" {
				k.that(w.RunsOn == "", "%s.runs_on: only for a place; a profile is its own label", at)
			} else {
				k.that(w.RunsOn != "" && w.RunsOn == strings.TrimSpace(w.RunsOn), "%s.runs_on: need the label of a runner there", at)
				k.that(!limited[w.Target] || c.Elsewhere == nil || c.Elsewhere.placeOf(w.RunsOn) == w.Place,
					"%s.runs_on: by elsewhere.places a job with %q does not run at %s, so its limit would not count it", at, w.RunsOn, w.Place)
			}
		}
		if len(ways) > 0 {
			k.that(end, "%s: the last place must have no limit, or paid: true, because the jobs go there when all others are full", at)
		}
	}
	some := false
	for i, repo := range c.Repositories {
		some = some || repo.Route
		if !repo.Route {
			continue
		}
		profiles, usable := map[string]bool{}, len(r.Kinds) == 0
		for _, kind := range r.Kinds {
			if !kind.For(repo.Name) {
				continue
			}
			usable = true
			for _, w := range kind.Places {
				if w.Profile != "" {
					profiles[w.Profile] = true
				}
			}
		}
		k.that(usable, "repositories[%d].route: there is no kind of job that it may use", i)
		for _, p := range slices.Sorted(maps.Keys(profiles)) {
			k.that(slices.Contains(repo.Profiles, p), "repositories[%d].route: jobs may be sent to %q, which is not in its profiles", i, p)
		}
	}
	k.that(some, "route: no repository has route: true")
}

func (c *Config) checkTarget(k *checker, at string, t Target) {
	k.that((t.Place == "") != (t.Profile == ""), "%s: need exactly one of place and profile", at)
	if t.Profile != "" {
		_, known := c.Profiles[t.Profile]
		k.that(known, "%s.profile: there is no profile %q", at, t.Profile)
	}
	if t.Place != "" && t.Place != GitHubPlace && c.Elsewhere != nil {
		k.that(slices.ContainsFunc(c.Elsewhere.Places, func(p Place) bool { return p.Name == t.Place }), "%s.place: elsewhere.places has no %q", at, t.Place)
	}
}

// placeOf says where a job with this label runs.
func (e *Elsewhere) placeOf(label string) string {
	fits := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(p string) bool {
			ok, _ := path.Match(strings.ToLower(p), strings.ToLower(label))
			return ok
		})
	}
	for _, p := range e.Places {
		if fits(p.Labels) {
			return p.Name
		}
	}
	if fits(Hosted) {
		return GitHubPlace
	}
	return ""
}
