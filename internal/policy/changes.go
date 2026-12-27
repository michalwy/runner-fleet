package policy

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Setting is one that a person may change while the fleet runs. The hard limits are not among them: they bound the cost.
type Setting struct {
	Name  string // where it is in the configuration, such as "profiles.fleet.idle_timeout"
	Value string // as it is written there
}

// knob reads and writes one setting of the fleet, a profile or a variant.
type knob[T any] struct {
	name string
	get  func(T) string
	set  func(*T, string) error
}

var fleetKnobs = []knob[Settings]{
	{
		"limits.soft_max_vms",
		func(s Settings) string { return strconv.Itoa(s.SoftMaxVMs) },
		func(s *Settings, value string) (err error) {
			s.SoftMaxVMs, err = softMaxVMs(value, s.MaxVMs)
			return err
		},
	},
	{
		"limits.soft_max_wait",
		func(s Settings) string { return text(s.SoftMaxWait) },
		func(s *Settings, value string) (err error) {
			s.SoftMaxWait, err = duration(value, time.Second)
			return err
		},
	},
}

var profileKnobs = []knob[Profile]{
	{
		"idle_timeout",
		func(p Profile) string { return text(p.IdleTimeout) },
		func(p *Profile, value string) (err error) {
			p.IdleTimeout, err = duration(value, time.Second)
			return err
		},
	},
	{
		"wait_for_slot",
		func(p Profile) string { return text(p.WaitForSlot) },
		func(p *Profile, value string) (err error) {
			if value == forever {
				p.WaitForSlot = Forever
				return nil
			}
			p.WaitForSlot, err = duration(value, 0)
			return err
		},
	},
}

// softKnobs are those of a variant, or of a profile without variants. The hard limit bounds them.
func softKnobs(maxVMs int) []knob[SoftLimit] {
	return []knob[SoftLimit]{
		{
			"soft_max_vms",
			func(l SoftLimit) string {
				if l.MaxVMs == nil {
					return Default
				}
				return strconv.Itoa(*l.MaxVMs)
			},
			func(l *SoftLimit, value string) error {
				if value == Default {
					l.MaxVMs = nil
					return nil
				}
				n, err := softMaxVMs(value, maxVMs)
				if err == nil {
					l.MaxVMs = &n
				}
				return err
			},
		},
		{
			"soft_max_wait",
			func(l SoftLimit) string {
				if l.MaxWait == nil {
					return Default
				}
				return text(*l.MaxWait)
			},
			func(l *SoftLimit, value string) error {
				if value == Default {
					l.MaxWait = nil
					return nil
				}
				d, err := duration(value, time.Second)
				if err == nil {
					l.MaxWait = &d
				}
				return err
			},
		},
	}
}

func softMaxVMs(value string, most int) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > most {
		return 0, fmt.Errorf("need a number from 0 to %d, which is max_vms", most)
	}
	return n, nil
}

const (
	forever = "forever"
	// Default as the value of a setting of a variant means that the one below limits counts.
	Default = "default"
)

func duration(value string, least time.Duration) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration like 90s or 10m", value)
	}
	if d < least {
		return 0, fmt.Errorf("need %s or more", text(least))
	}
	return d, nil
}

// text writes a duration as a person does: 5m and not 5m0s.
func text(d time.Duration) string {
	if d == Forever {
		return forever
	}
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func inProfile(profile, name string) string { return "profiles." + profile + "." + name }

func inVariant(profile, variant, name string) string {
	if variant != "" {
		name = "variants." + variant + "." + name
	}
	return inProfile(profile, name)
}

// softLimits returns what each variant has of its own. A profile without variants has one without a name.
func (p Profile) softLimits() map[string]SoftLimit {
	if len(p.Variants) == 0 {
		return map[string]SoftLimit{"": p.Soft}
	}
	all := map[string]SoftLimit{}
	for name, v := range p.Variants {
		all[name] = v.Soft
	}
	return all
}

// withSoft returns the profile with another soft limit of one variant. It changes nothing that others refer to.
func (p Profile) withSoft(variant string, l SoftLimit) Profile {
	if variant == "" {
		p.Soft = l
		return p
	}
	p.Variants = maps.Clone(p.Variants)
	v := p.Variants[variant]
	v.Soft = l
	p.Variants[variant] = v
	return p
}

// Changeable lists what can be changed, with the values of now.
func (s Settings) Changeable() []Setting {
	var all []Setting
	for _, k := range fleetKnobs {
		all = append(all, Setting{k.name, k.get(s)})
	}
	for _, name := range slices.Sorted(maps.Keys(s.Profiles)) {
		for _, k := range profileKnobs {
			all = append(all, Setting{inProfile(name, k.name), k.get(s.Profiles[name])})
		}
		own := s.Profiles[name].softLimits()
		for _, variant := range slices.Sorted(maps.Keys(own)) {
			for _, k := range softKnobs(s.MaxVMs) {
				all = append(all, Setting{inVariant(name, variant, k.name), k.get(own[variant])})
			}
		}
	}
	return all
}

// With returns the settings with the changes of a person. One that is wrong does not count, and wrong says why.
func (s Settings) With(changes map[string]string) (changed Settings, wrong map[string]error) {
	wrong = map[string]error{}
	s.Profiles = maps.Clone(s.Profiles)
	for name, value := range changes {
		next := s
		if err := next.set(name, value); err != nil {
			wrong[name] = err
			continue
		}
		s = next
	}
	return s, wrong
}

var errNoSetting = errors.New("the configuration has no such setting that could be changed")

func (s *Settings) set(name, value string) error {
	for _, k := range fleetKnobs {
		if name == k.name {
			return k.set(s, value)
		}
	}
	for profile, p := range s.Profiles {
		for _, k := range profileKnobs {
			if name != inProfile(profile, k.name) {
				continue
			}
			err := k.set(&p, value)
			if err == nil {
				s.Profiles[profile] = p
			}
			return err
		}
		for variant, own := range p.softLimits() {
			for _, k := range softKnobs(s.MaxVMs) {
				if name != inVariant(profile, variant, k.name) {
					continue
				}
				err := k.set(&own, value)
				if err == nil {
					s.Profiles[profile] = p.withSoft(variant, own)
				}
				return err
			}
		}
	}
	return errNoSetting
}

// Change checks a new value and returns how it is written, or nothing if it is the one that these settings have.
func (s Settings) Change(name, value string) (string, error) {
	changed, wrong := s.With(map[string]string{name: value})
	if err := wrong[name]; err != nil {
		return "", err
	}
	is := func(one Setting) bool { return one.Name == name }
	before, after := s.Changeable(), changed.Changeable()
	i := slices.IndexFunc(after, is)
	if after[i] == before[i] {
		return "", nil
	}
	return after[i].Value, nil
}
