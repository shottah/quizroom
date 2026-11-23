package format

import (
	"math"
	"testing"
)

func TestKindRules(t *testing.T) {
	cases := []struct {
		kind                    Kind
		minO, maxO, minC, maxC  int
		dropped                 string
		checkboxes, saysHowMany bool
	}{
		{Single, 4, 4, 1, 1, ReasonSingle, false, false},
		{Multi, 4, 5, 2, 3, ReasonMulti, true, false},
		{Choose, 5, 6, 2, 3, ReasonChoose, true, true},
	}
	for _, c := range cases {
		r, ok := c.kind.Rules()
		if !ok {
			t.Fatalf("%s: no rules", c.kind)
		}
		if r.MinOptions != c.minO || r.MaxOptions != c.maxO || r.MinCorrect != c.minC || r.MaxCorrect != c.maxC ||
			r.Dropped != c.dropped || r.Checkboxes != c.checkboxes || r.SaysHowMany != c.saysHowMany {
			t.Errorf("%s: got %+v", c.kind, r)
		}
	}

	rules := func(k Kind) Rules {
		r, _ := k.Rules()
		return r
	}
	floors := []struct {
		kind Kind
		n, c int
		want float64
	}{
		{Single, 4, 1, 0.25},
		{Multi, 4, 2, 1.0 / 15},
		{Multi, 5, 3, 1.0 / 31},
		{Choose, 5, 2, 0.1},
		{Choose, 6, 3, 0.05},
		{Choose, 6, 2, 1.0 / 15},
	}
	for _, f := range floors {
		if got := rules(f.kind).Floor(f.n, f.c); math.Abs(got-f.want) > 1e-9 {
			t.Errorf("%s Floor(%d,%d) = %v, want %v", f.kind, f.n, f.c, got, f.want)
		}
	}
	if got := (Rules{}).Floor(4, 1); got != 0 {
		t.Errorf("Floor with no floor func = %v, want 0", got)
	}

	if got := rules(Single).MaxTicks(4, 1); got != 1 {
		t.Errorf("single MaxTicks = %d, want 1", got)
	}
	if got := rules(Multi).MaxTicks(5, 3); got != 5 {
		t.Errorf("multi MaxTicks = %d, want 5", got)
	}
	if got := rules(Choose).MaxTicks(6, 3); got != 3 {
		t.Errorf("choose MaxTicks = %d, want 3", got)
	}
	if got := rules(Choose).ToPick(2); got != 2 {
		t.Errorf("choose ToPick = %d, want 2", got)
	}
	if got := rules(Multi).ToPick(3); got != 0 {
		t.Errorf("multi ToPick = %d, want 0", got)
	}

	if _, ok := Kind("essay").Rules(); ok {
		t.Error("unknown kind must have no rules")
	}
}
