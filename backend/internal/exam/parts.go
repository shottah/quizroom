// Package exam is the exam flow: the pure, database-free planning of a paper
// (how it is split into writing calls and how it is put in order) and scoring
// of a sitting, and the service behind the exam pages.
package exam

import (
	"math/rand/v2"
	"sort"

	"quizroom/internal/format"
)

// PerCall is the most questions one paper-writing call is asked for.
const PerCall = 10

// Part is one call: Single + Choose questions for the rubric section Section.
type Part struct {
	Section, Single, Choose int
}

// Parts splits a rubric (exact question counts per section) into calls of at
// most perCall questions, spreading the paper's choose questions over the
// sections, and each section's over its parts, in proportion to size.
func Parts(sections []int, choose, perCall int) []Part {
	chooseBySection := share(choose, sections)
	var parts []Part
	for s, n := range sections {
		if n <= 0 {
			continue
		}
		k := (n + perCall - 1) / perCall
		sizes := make([]int, k)
		for i := range sizes {
			sizes[i] = n / k
			if i < n%k {
				sizes[i]++
			}
		}
		for i, c := range share(chooseBySection[s], sizes) {
			parts = append(parts, Part{Section: s, Single: sizes[i] - c, Choose: c})
		}
	}
	return parts
}

// share splits n over buckets in proportion to their sizes: the floor of each
// share, then the remainder one at a time by largest fractional part, earlier
// buckets first on a tie, never more than a bucket's size.
func share(n int, sizes []int) []int {
	total := 0
	for _, s := range sizes {
		total += s
	}
	out := make([]int, len(sizes))
	if total == 0 || n <= 0 {
		return out
	}
	frac := make([]int, len(sizes))
	left := n
	for i, s := range sizes {
		out[i] = n * s / total
		frac[i] = n * s % total
		left -= out[i]
	}
	order := make([]int, len(sizes))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return frac[order[a]] > frac[order[b]] })
	for left > 0 {
		gave := false
		for _, i := range order {
			if left > 0 && out[i] < sizes[i] {
				out[i]++
				left--
				gave = true
			}
		}
		if !gave {
			break
		}
	}
	return out
}

// Placed is a question in the paper and the rubric section it belongs to.
type Placed struct {
	Section  int
	Question format.Question
}

// Assemble puts every written question in one random order. Element i is
// paper position i+1.
func Assemble(bySection [][]format.Question, rng *rand.Rand) []Placed {
	var out []Placed
	for s, qs := range bySection {
		for _, q := range qs {
			out = append(out, Placed{Section: s, Question: q})
		}
	}
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}
