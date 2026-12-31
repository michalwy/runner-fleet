package route

import (
	"reflect"
	"strings"
	"testing"
)

var (
	free  = Place{"GitHub", false}
	other = Place{"Example", false}
	fleet = Place{"fleet", true}
	kinds = map[string][]Way{"test": {{free, "ubuntu-24.04", 0, 1}, {other, "example-2", 1, 1}, {fleet, "fleet", 2, 1}}, "own": {{fleet, "fleet", 0, 1}},
		"big":    {{free, "large", 0, 0}, {other, "example-4", 1, 2}, {fleet, "fleet", 2, 1}},
		"shared": {{free, "ubuntu-24.04", 0, 1}, {other, "example-2", 0, 1}, {fleet, "fleet", 1, 1}}}
)

func TestChoose(t *testing.T) {
	for name, c := range map[string]struct {
		limits map[Place]Limit
		use    map[Place]Use
		asks   string
		want   map[string]any
		sent   map[Place]int
	}{
		"no limits":   {asks: "a: test\nb: own", want: map[string]any{"a": "ubuntu-24.04", "b": "fleet"}, sent: map[Place]int{free: 1, fleet: 1}},
		"jobs before": {limits: map[Place]Limit{free: {Jobs: 3}, other: {Jobs: 1}}, use: map[Place]Use{free: {Jobs: 1}}, asks: "a: test * 4\nb: test", want: map[string]any{"a": []string{"ubuntu-24.04", "ubuntu-24.04", "example-2", "fleet"}, "b": "fleet"}, sent: map[Place]int{free: 2, other: 1, fleet: 2}},
		"minutes":     {limits: map[Place]Limit{free: {Minutes: 100}, other: {Minutes: 20}}, use: map[Place]Use{free: {Minutes: 81}, other: {Minutes: 19}}, asks: "a: test\nb: test", want: map[string]any{"a": "ubuntu-24.04", "b": "fleet"}, sent: map[Place]int{free: 1, fleet: 1}},
		"unknown":     {limits: map[Place]Limit{free: {Jobs: 9}}, use: map[Place]Use{free: {Unknown: "no answer"}, other: {Unknown: "no limit, so it does not matter"}}, asks: "a: test", want: map[string]any{"a": "example-2"}, sent: map[Place]int{other: 1}},
		"one part":    {asks: "a: own * 1", want: map[string]any{"a": []string{"fleet"}}, sent: map[Place]int{fleet: 1}},
		"shared":      {limits: map[Place]Limit{free: {Minutes: 200}, other: {Minutes: 100}}, asks: "a: shared * 6", want: map[string]any{"a": []string{"ubuntu-24.04", "example-2", "ubuntu-24.04", "ubuntu-24.04", "example-2", "ubuntu-24.04"}}, sent: map[Place]int{free: 4, other: 2}},
		"shared, one had much": {limits: map[Place]Limit{free: {Minutes: 200}, other: {Minutes: 100}}, use: map[Place]Use{free: {Minutes: 175}, other: {Minutes: 70}}, asks: "a: shared * 6",
			want: map[string]any{"a": []string{"example-2", "example-2", "ubuntu-24.04", "example-2", "ubuntu-24.04", "fleet"}}, sent: map[Place]int{free: 2, other: 3, fleet: 1}},
		"shared, many at once":                  {limits: map[Place]Limit{free: {Minutes: 2000, Jobs: 2}, other: {Minutes: 1000}}, use: map[Place]Use{other: {Minutes: 500}}, asks: "a: shared * 3", want: map[string]any{"a": []string{"ubuntu-24.04", "ubuntu-24.04", "example-2"}}, sent: map[Place]int{free: 2, other: 1}},
		"shared, only one has few jobs at once": {limits: map[Place]Limit{free: {Minutes: 1000}, other: {Minutes: 1000, Jobs: 3}}, asks: "a: shared * 8", want: map[string]any{"a": []string{"ubuntu-24.04", "example-2", "ubuntu-24.04", "example-2", "ubuntu-24.04", "example-2", "ubuntu-24.04", "ubuntu-24.04"}}, sent: map[Place]int{free: 5, other: 3}},
		"shared, only jobs":                     {limits: map[Place]Limit{free: {Jobs: 4}, other: {Jobs: 2}}, asks: "a: shared * 3", want: map[string]any{"a": []string{"ubuntu-24.04", "example-2", "ubuntu-24.04"}}, sent: map[Place]int{free: 2, other: 1}},
		"a minute counts twice": {limits: map[Place]Limit{free: {Minutes: 1, Jobs: 1}, other: {Minutes: 50}}, use: map[Place]Use{free: {Minutes: 5}}, asks: "a: big * 4\nb: test\nc: test",
			want: map[string]any{"a": []string{"large", "example-4", "example-4", "fleet"}, "b": "example-2", "c": "fleet"}, sent: map[Place]int{free: 1, other: 3, fleet: 2}},
		"shared, one unknown": {limits: map[Place]Limit{free: {Minutes: 200}, other: {Minutes: 100}}, use: map[Place]Use{free: {Unknown: "no answer"}, other: {Minutes: 90}}, asks: "a: shared * 2", want: map[string]any{"a": []string{"example-2", "fleet"}}, sent: map[Place]int{other: 1, fleet: 1}},
	} {
		asks, err := Parse(c.asks)
		if err != nil {
			t.Fatal(name, err)
		}
		before := c.use[free]
		got, ways, err := Choose(kinds, c.limits, c.use, asks)
		sent := map[Place]int{}
		for w, n := range ways {
			sent[w.Place] += n
		}
		if err != nil || !reflect.DeepEqual(got, c.want) || !reflect.DeepEqual(sent, c.sent) {
			t.Errorf("%s: %v, %v, %v", name, got, sent, err)
		}
		if c.use[free] != before {
			t.Errorf("%s: what was given has changed", name)
		}
	}
	if _, _, err := Choose(kinds, nil, nil, []Ask{{Name: "a", Kind: "huge"}}); err == nil || !strings.Contains(err.Error(), "big, own, shared, test") {
		t.Errorf("an unknown kind: %v", err)
	}
}

func TestParse(t *testing.T) {
	got, err := Parse("\n  build : test \r\n# not this\ne2e: test*12\n_x-1: big-2 * 3\n")
	if want := []Ask{{"build", "test", 0}, {"e2e", "test", 12}, {"_x-1", "big-2", 3}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range []string{"", "# a: test", "build", "build: Test", "a b: test", "a: test * 0", "a: test * -1", "a: test\na: test", "a: test * 999\nb: test * 2", "a: test * 12345", "1a: test"} {
		if got, err := Parse(bad); err == nil {
			t.Errorf("%q is accepted: %v", bad, got)
		}
	}
}
