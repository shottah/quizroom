package exam

import "math"

// Scored is one sitting answer as its score sees it: the index of its rubric
// section, whether it was right, and whether its question has been voided
// (flagged as wrong), which leaves it out of every count.
type Scored struct {
	Section         int
	Correct, Voided bool
}

// SectionScore is one section's right answers out of the ones that count.
type SectionScore struct {
	Name    string `json:"name"`
	Right   int    `json:"right"`
	Counted int    `json:"counted"`
}

// Score is a sitting's right answers out of the ones that count, overall and
// by section, and how many were voided.
type Score struct {
	Right, Counted, Percent, Voided int
	Sections                        []SectionScore
}

// Tally scores answers against the rubric's sections, named in order. A voided
// answer is counted in Voided and left out of everything else, its section
// included.
func Tally(answers []Scored, sections []string) Score {
	sc := Score{Sections: make([]SectionScore, len(sections))}
	for i, name := range sections {
		sc.Sections[i].Name = name
	}
	for _, a := range answers {
		if a.Voided {
			sc.Voided++
			continue
		}
		sc.Counted++
		if a.Correct {
			sc.Right++
		}
		if a.Section < 0 || a.Section >= len(sc.Sections) {
			continue
		}
		sc.Sections[a.Section].Counted++
		if a.Correct {
			sc.Sections[a.Section].Right++
		}
	}
	sc.Percent = Percent(sc.Right, sc.Counted)
	return sc
}

// Percent is right out of counted as a whole percentage, rounded, and 0 when
// nothing counted.
func Percent(right, counted int) int {
	if counted <= 0 {
		return 0
	}
	return int(math.Round(100 * float64(right) / float64(counted)))
}

// GuidePercent is the pass mark as a rough raw percentage: 100 × mark ÷ scale,
// rounded. A scaled pass mark can't be worked out from a practice paper, so
// this is only a guide line.
func GuidePercent(passMark, passScale int) int {
	if passScale <= 0 {
		return 0
	}
	return int(math.Round(100 * float64(passMark) / float64(passScale)))
}
