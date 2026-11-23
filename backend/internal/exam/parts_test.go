package exam

import (
	"math/rand/v2"
	"reflect"
	"testing"

	"quizroom/internal/format"
)

func TestPartsExample(t *testing.T) {
	parts := Parts([]int{19, 17, 16, 13}, 10, 10)
	var sizes []int
	chooseBy := map[int]int{}
	totalBy := map[int]int{}
	perSection := map[int][][2]int{}
	for _, p := range parts {
		n := p.Single + p.Choose
		if n > 10 {
			t.Fatalf("part %+v over 10", p)
		}
		sizes = append(sizes, n)
		chooseBy[p.Section] += p.Choose
		totalBy[p.Section] += n
		perSection[p.Section] = append(perSection[p.Section], [2]int{p.Single, p.Choose})
	}
	if want := []int{10, 9, 9, 8, 8, 8, 7, 6}; !reflect.DeepEqual(sizes, want) {
		t.Fatalf("sizes %v, want %v", sizes, want)
	}
	for s, want := range []int{3, 3, 2, 2} {
		if chooseBy[s] != want {
			t.Fatalf("section %d choose %d, want %d", s, chooseBy[s], want)
		}
	}
	for s, want := range []int{19, 17, 16, 13} {
		if totalBy[s] != want {
			t.Fatalf("section %d total %d, want %d", s, totalBy[s], want)
		}
	}
	// Choose per part: section 1 [2,1], section 2 [2,1], sections 3 and 4 [1,1].
	for s, want := range [][]int{{2, 1}, {2, 1}, {1, 1}, {1, 1}} {
		var got []int
		for _, c := range perSection[s] {
			got = append(got, c[1])
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("section %d choose per part %v, want %v", s, got, want)
		}
	}
}

func TestPartsEdges(t *testing.T) {
	for _, p := range Parts([]int{19, 17}, 0, 10) {
		if p.Choose != 0 {
			t.Fatalf("choose 0 but %+v", p)
		}
	}
	for _, p := range Parts([]int{19, 17}, 36, 10) {
		if p.Single != 0 {
			t.Fatalf("choose = total but %+v", p)
		}
	}
	if got, want := Parts([]int{1}, 1, 10), []Part{{0, 0, 1}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := Parts([]int{19, 17, 16}, 5, 100); len(got) != 3 {
		t.Fatalf("perCall 100 gave %d parts, want 3", len(got))
	}
	if got, want := Parts([]int{5, 5}, 1, 10), []Part{{0, 4, 1}, {1, 5, 0}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAssembleMixesSections(t *testing.T) {
	var by [][]format.Question
	for s := 0; s < 3; s++ {
		var qs []format.Question
		for i := 0; i < 4; i++ {
			qs = append(qs, format.Question{Stem: string(rune('a'+s)) + string(rune('0'+i))})
		}
		by = append(by, qs)
	}
	sections := func(ps []Placed) []int {
		var out []int
		for _, p := range ps {
			out = append(out, p.Section)
		}
		return out
	}
	got := Assemble(by, rand.New(rand.NewPCG(1, 2)))
	if len(got) != 12 {
		t.Fatalf("len %d, want 12", len(got))
	}
	counts := map[int]int{}
	for _, p := range got {
		counts[p.Section]++
	}
	if !reflect.DeepEqual(counts, map[int]int{0: 4, 1: 4, 2: 4}) {
		t.Fatalf("counts %v", counts)
	}
	if reflect.DeepEqual(sections(got), []int{0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2}) {
		t.Fatal("paper is grouped by section")
	}
	again := Assemble(by, rand.New(rand.NewPCG(1, 2)))
	if !reflect.DeepEqual(got, again) {
		t.Fatal("same seed gave a different order")
	}
}
