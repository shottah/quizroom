package format

import "quizroom/internal/rating"

// ChatKinds are the kinds Claude may write in the chat; PaperKinds are the
// kinds an exam paper holds.
var (
	ChatKinds  = []Kind{Single, Multi}
	PaperKinds = []Kind{Single, Choose}
)

// Rules is everything the rest of the app needs to know about a kind, so
// nothing branches on the kind itself.
type Rules struct {
	MinOptions, MaxOptions int
	MinCorrect, MaxCorrect int
	Dropped                string // the reason shown when a question of this kind has the wrong shape
	Checkboxes             bool   // answered with checkboxes rather than radio buttons
	SaysHowMany            bool   // the stem tells the learner how many to pick
	floor                  func(options, correct int) float64
}

var kindRules = map[Kind]Rules{
	Single: {
		MinOptions: 4, MaxOptions: 4, MinCorrect: 1, MaxCorrect: 1, Dropped: ReasonSingle,
		floor: func(options, _ int) float64 { return rating.GuessFloor(false, options) },
	},
	Multi: {
		MinOptions: 4, MaxOptions: 5, MinCorrect: 2, MaxCorrect: 3, Dropped: ReasonMulti,
		Checkboxes: true,
		floor:      func(options, _ int) float64 { return rating.GuessFloor(true, options) },
	},
	Choose: {
		MinOptions: 5, MaxOptions: 6, MinCorrect: 2, MaxCorrect: 3, Dropped: ReasonChoose,
		Checkboxes: true, SaysHowMany: true,
		floor: rating.ChooseFloor,
	},
}

// Rules returns the rules of a kind; false for an unknown kind.
func (k Kind) Rules() (Rules, bool) {
	r, ok := kindRules[k]
	return r, ok
}

// Floor is the chance of a lucky guess on a question of this shape.
func (r Rules) Floor(options, correct int) float64 {
	if r.floor == nil {
		return 0
	}
	return r.floor(options, correct)
}

// MaxTicks is how many options the learner may tick: one for radio buttons,
// all of them for pick-all, exactly the stated number when the stem says how
// many.
func (r Rules) MaxTicks(options, correct int) int {
	switch {
	case r.SaysHowMany:
		return correct
	case r.Checkboxes:
		return options
	}
	return 1
}

// ToPick is the number the stem tells the learner to pick, or 0 when it does
// not say.
func (r Rules) ToPick(correct int) int {
	if r.SaysHowMany {
		return correct
	}
	return 0
}
