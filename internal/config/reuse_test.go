package config

import (
	"os"
	"strings"
	"testing"
)

func TestReuse(t *testing.T) {
	b, err := os.ReadFile("testdata/earlier/first.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		slots, reuse string
		noReuse, bad bool
	}{
		{"2", "", false, false}, {"2", "reuse: true", false, false}, {"1", "reuse: false", true, false}, {"2", "reuse: false", true, true},
	} {
		text := strings.Replace(string(b), "slots: 2", "slots: "+test.slots+"\n    "+test.reuse, 1)
		c, err := Parse([]byte(text))
		if bad := err != nil; bad != test.bad || bad && !strings.Contains(err.Error(), "profiles.fleet.reuse") {
			t.Errorf("slots %s, %q: %v", test.slots, test.reuse, err)
		}
		if c != nil && c.Policy().Profiles["fleet"].NoReuse != test.noReuse {
			t.Errorf("slots %s, %q: %+v", test.slots, test.reuse, c.Policy())
		}
	}
	one := strings.Replace(string(b), "slots: 2", "slots: 1\n    reuse: false", 1)
	larger := strings.Replace(one, "type: ", "slots: 2, type: ", 1)
	if _, err := Parse([]byte(larger)); larger == one || err == nil {
		t.Error("a kind of VM with two slots is accepted")
	}
}
