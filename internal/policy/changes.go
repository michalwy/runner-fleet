package policy

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Setting is one that a person may change while the fleet runs. The hard limits are not among them: they bound the cost.
type Setting struct {
	Name  string // where it is in the configuration, such as "profiles.fleet.idle_timeout"
	Value string // as it is written there
}

// knob reads and writes one setting of a profile.
type knob struct {
	name string
	get  func(Profile) string
	set  func(*Profile, string) error
}

var profileKnobs = []knob{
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

const forever = "forever"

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

// Changeable lists what can be changed, with the values of now.
func (s Settings) Changeable() []Setting {
	var all []Setting
	for _, name := range slices.Sorted(maps.Keys(s.Profiles)) {
		for _, k := range profileKnobs {
			all = append(all, Setting{inProfile(name, k.name), k.get(s.Profiles[name])})
		}
	}
	return all
}

// With returns the settings with the changes of a person. One that is wrong does not count, and wrong says why.
func (s Settings) With(changes map[string]string) (changed Settings, wrong map[string]error) {
	wrong = map[string]error{}
	s.Profiles = maps.Clone(s.Profiles)
	for name, value := range changes {
		if err := s.set(name, value); err != nil {
			wrong[name] = err
		}
	}
	return s, wrong
}

var errNoSetting = errors.New("the configuration has no such setting that could be changed")

func (s *Settings) set(name, value string) error {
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
