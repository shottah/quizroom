package exam

import (
	"reflect"
	"testing"
)

func TestTally(t *testing.T) {
	answers := []Scored{
		{Section: 0, Correct: true},
		{Section: 1, Correct: false},
		{Section: 0, Correct: true, Voided: true}, // right, but voided: out of everything
		{Section: 0, Correct: false},
		{Section: 1, Correct: true},
		{Section: 1, Correct: false, Voided: true},
		{Section: 1, Correct: true},
	}
	got := Tally(answers, []string{"Section A", "Section B"})
	want := Score{Right: 3, Counted: 5, Percent: 60, Voided: 2, Sections: []SectionScore{
		{Name: "Section A", Right: 1, Counted: 2},
		{Name: "Section B", Right: 2, Counted: 3},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Tally = %+v, want %+v", got, want)
	}

	// A section whose every question was voided counts nothing.
	got = Tally([]Scored{{Section: 0, Correct: true}, {Section: 1, Correct: true, Voided: true}}, []string{"Section A", "Section B"})
	want = Score{Right: 1, Counted: 1, Percent: 100, Voided: 1, Sections: []SectionScore{
		{Name: "Section A", Right: 1, Counted: 1},
		{Name: "Section B", Right: 0, Counted: 0},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Tally = %+v, want %+v", got, want)
	}

	got = Tally(nil, []string{"Section A"})
	want = Score{Sections: []SectionScore{{Name: "Section A"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("empty Tally = %+v, want %+v", got, want)
	}
}

func TestPercent(t *testing.T) {
	for _, c := range []struct{ right, counted, want int }{
		{2, 5, 40}, {49, 65, 75}, {1, 3, 33}, {2, 3, 67}, {1, 8, 13}, {0, 4, 0}, {0, 0, 0},
	} {
		if got := Percent(c.right, c.counted); got != c.want {
			t.Fatalf("Percent(%d, %d) = %d, want %d", c.right, c.counted, got, c.want)
		}
	}
}

func TestGuidePercent(t *testing.T) {
	for _, c := range []struct{ mark, scale, want int }{
		{720, 1000, 72}, {70, 100, 70}, {700, 1000, 70}, {655, 1000, 66},
	} {
		if got := GuidePercent(c.mark, c.scale); got != c.want {
			t.Fatalf("GuidePercent(%d, %d) = %d, want %d", c.mark, c.scale, got, c.want)
		}
	}
}
