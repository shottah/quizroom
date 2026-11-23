package exam

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"quizroom/internal/mistakes"
	"quizroom/internal/store"
)

// The submit compute's mistake rules, on hand-built state: one mistake, m,
// tagged on wrong options, and question p at position p, answered by answer
// 10p. Every case is a timeout, so no debrief is queued.
func TestScoreSittingMistakeRules(t *testing.T) {
	const m = int64(7)
	start := time.Date(2026, 11, 18, 20, 0, 0, 0, time.UTC)
	now := start.Add(2 * time.Hour)
	var (
		dueAtStart = mistakes.State{Status: mistakes.Active, Stage: 1, DueAt: start.Add(-time.Hour)}
		dueMidway  = mistakes.State{Status: mistakes.Active, Stage: 1, DueAt: start.Add(time.Hour)} // due after the start, before the submit
		notDue     = mistakes.State{Status: mistakes.Active, Stage: 1, DueAt: now.Add(24 * time.Hour)}
		watching   = mistakes.State{Status: mistakes.Watching}
	)
	// question is held: single-answer with option 0 right or, with choose, a
	// Choose TWO of five options with 0 and 1 right. m tags the wrong options
	// listed.
	question := func(id int64, choose bool, tagged ...int) store.Question {
		q := store.Question{ID: id, Kind: "single", Status: "held", MistakeIDs: []int64{}}
		options, right := 4, 1
		if choose {
			q.Kind, options, right = "choose", 5, 2
		}
		for i := 0; i < options; i++ {
			q.Options = append(q.Options, store.Option{Text: fmt.Sprint(i), Correct: i < right})
		}
		for _, i := range tagged {
			q.Options[i].MistakeID = m
		}
		if len(tagged) > 0 {
			q.MistakeIDs = []int64{m}
		}
		return q
	}
	voided := question(1, false, 1)
	voided.Status = "flagged"
	hit := func(answer int64) store.SittingMistakeChange {
		return store.SittingMistakeChange{AnswerID: answer, Change: store.MistakeChange{ID: m, State: mistakes.Hit(now), Event: mistakes.HitEvent}}
	}
	cleared := func(answer int64, from mistakes.State) store.SittingMistakeChange {
		return store.SittingMistakeChange{AnswerID: answer,
			Change: store.MistakeChange{ID: m, State: mistakes.Advance(from, now), Event: mistakes.ClearEvent}}
	}

	for _, c := range []struct {
		name    string
		resit   bool
		state   mistakes.State // m's state when the sitting is submitted
		qs      []store.Question
		picks   [][]int // the choice at each position
		correct map[int64]bool
		release []int64
		changes []store.SittingMistakeChange
	}{
		{name: "a right answer clears a mistake due at the start", state: dueAtStart,
			qs: []store.Question{question(1, false, 1)}, picks: [][]int{{0}},
			correct: map[int64]bool{10: true}, changes: []store.SittingMistakeChange{cleared(10, dueAtStart)}},
		{name: "a right answer whose mistake isn't due at the start changes nothing", state: notDue,
			qs: []store.Question{question(1, false, 1)}, picks: [][]int{{0}},
			correct: map[int64]bool{10: true}},
		{name: "a right answer never clears a watching mistake", state: watching,
			qs: []store.Question{question(1, false, 1)}, picks: [][]int{{0}},
			correct: map[int64]bool{10: true}},
		{name: "a mistake that fell due between the start and the submit isn't cleared", state: dueMidway,
			qs: []store.Question{question(1, false, 1)}, picks: [][]int{{0}},
			correct: map[int64]bool{10: true}},
		{name: "a hit, then a later right answer tagged with the same mistake: the hit only", state: dueAtStart,
			qs: []store.Question{question(1, false, 1), question(2, false, 1)}, picks: [][]int{{1}, {0}},
			correct: map[int64]bool{10: false, 20: true}, release: []int64{1},
			changes: []store.SittingMistakeChange{hit(10)}},
		{name: "a right answer, then a later hit: the clear, then the hit", state: dueAtStart,
			qs: []store.Question{question(1, false, 1), question(2, false, 1)}, picks: [][]int{{0}, {1}},
			correct: map[int64]bool{10: true, 20: false}, release: []int64{2},
			changes: []store.SittingMistakeChange{cleared(10, dueAtStart), hit(20)}},
		{name: "two right answers tagged with one due mistake: one clear", state: dueAtStart,
			qs: []store.Question{question(1, false, 1), question(2, false, 1)}, picks: [][]int{{0}, {0}},
			correct: map[int64]bool{10: true, 20: true},
			changes: []store.SittingMistakeChange{cleared(10, dueAtStart)}},
		{name: "two chosen wrong options that share a mistake: one hit", state: dueAtStart,
			qs: []store.Question{question(1, true, 2, 3)}, picks: [][]int{{2, 3}},
			correct: map[int64]bool{10: false}, release: []int64{1},
			changes: []store.SittingMistakeChange{hit(10)}},
		{name: "a resit records the hit and no clear", resit: true, state: dueAtStart,
			qs: []store.Question{question(1, false, 1), question(2, false, 1)}, picks: [][]int{{0}, {1}},
			correct: map[int64]bool{10: true, 20: false}, release: []int64{2},
			changes: []store.SittingMistakeChange{hit(20)}},
		{name: "a voided question is skipped: no verdict, no hit, no release", state: dueAtStart,
			qs: []store.Question{voided, question(2, false, 1)}, picks: [][]int{{1}, {0}},
			correct: map[int64]bool{20: true}, changes: []store.SittingMistakeChange{cleared(20, dueAtStart)}},
	} {
		listed := store.Mistake{ID: m, Status: string(c.state.Status), Stage: c.state.Stage}
		if !c.state.DueAt.IsZero() {
			due := c.state.DueAt
			listed.DueAt = &due
		}
		st := store.SubmitState{Sitting: store.Sitting{ID: 3, StartedAt: start, Resit: c.resit},
			Questions: map[int64]store.Question{}, Mistakes: map[int64]store.Mistake{m: listed}}
		for i, q := range c.qs {
			st.Questions[q.ID] = q
			st.Answers = append(st.Answers, store.SittingAnswer{ID: 10 * int64(i+1), Position: i + 1, QuestionID: q.ID, Chosen: c.picks[i]})
		}
		got := scoreSitting(st, now, true, "")
		if want := (store.SubmitUpdate{Correct: c.correct, Release: c.release, Changes: c.changes}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, want)
		}
	}
}
