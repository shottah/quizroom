package store_test

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/exam"
	"quizroom/internal/mistakes"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// voiding is paperExam's paper 1, with m tagged on question 2's wrong option 1
// and other on question 4's wrong option 2, both active and due from now, and
// an exam service on a clock the test moves.
type voiding struct {
	st       *store.Store
	url      string
	exams    *exam.Service
	at       time.Time
	ex       store.Exam
	paper    store.Paper
	qs       []store.Question // by position
	m, other store.Mistake
}

func newVoiding(t *testing.T) *voiding {
	t.Helper()
	st, url := storetest.Open(t)
	v := &voiding{st: st, url: url, at: now, ex: paperExam(t, st)}
	var err error
	if v.m, _, err = st.AddMistake(ctx, "example", "objective-1", "the cheapest option is always right", "read the requirements first", mistakes.Chat, now); err != nil {
		t.Fatal(err)
	}
	if v.other, _, err = st.AddMistake(ctx, "example", "objective-1", "a bigger instance is always faster", "measure it first", mistakes.Chat, now); err != nil {
		t.Fatal(err)
	}
	pq := paperQuestions(v.ex, "one")
	pq[1].Question.Options[1].Mistake = fmt.Sprintf("m%d", v.m.ID)
	pq[3].Question.Options[2].Mistake = fmt.Sprintf("m%d", v.other.ID)
	if _, err := st.StorePaper(ctx, v.ex.ID, 0, pq, now); err != nil {
		t.Fatal(err)
	}
	papers, err := st.ExamPapers(ctx, v.ex.ID)
	if err != nil || len(papers) != 1 {
		t.Fatalf("%v %+v", err, papers)
	}
	v.paper = papers[0]
	if v.qs, err = st.PaperQuestions(ctx, v.paper.ID); err != nil || len(v.qs) != 5 {
		t.Fatalf("%v %+v", err, v.qs)
	}
	v.exams = &exam.Service{St: st, Now: func() time.Time { return v.at }, Rand: rand.New(rand.NewPCG(7, 7))}
	return v
}

// start starts a sitting of the paper and ticks the options given at each
// position.
func (v *voiding) start(t *testing.T, ticks map[int][]int) int64 {
	t.Helper()
	s, err := v.exams.StartSitting(ctx, v.paper.ID)
	if err != nil {
		t.Fatal(err)
	}
	v.tick(t, s.SittingID, ticks)
	return s.SittingID
}

func (v *voiding) tick(t *testing.T, sittingID int64, ticks map[int][]int) {
	t.Helper()
	for position, chosen := range ticks {
		if _, err := v.exams.SaveAnswer(ctx, sittingID, position, chosen, false); err != nil {
			t.Fatalf("ticking %v at %d: %v", chosen, position, err)
		}
	}
}

// submit presses Submit an hour on.
func (v *voiding) submit(t *testing.T, id int64) exam.SittingView {
	t.Helper()
	v.at = v.at.Add(time.Hour)
	got, err := v.exams.Submit(ctx, id, false)
	if err != nil || got.Results == nil {
		t.Fatalf("%+v %v", got, err)
	}
	return got
}

func (v *voiding) view(t *testing.T, id int64) exam.SittingView {
	t.Helper()
	got, err := v.exams.Sitting(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// sittingEvents counts the hits and clears that sitting answers to the
// question caused.
func (v *voiding) sittingEvents(t *testing.T, questionID int64) int {
	t.Helper()
	conn, err := pgx.Connect(ctx, v.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM mistake_events e JOIN sitting_answers a ON a.id = e.sitting_answer_id
		WHERE a.question_id = $1`, questionID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// score is a sitting's score as its results show it.
type score struct {
	Right, Counted, Percent, Voided int
	Sections                        []exam.SectionScore
}

func scoreOf(r *exam.Results) score {
	return score{r.Right, r.Counted, r.Percent, r.Voided, r.Sections}
}

func sections(aRight, aCounted, bRight, bCounted int) []exam.SectionScore {
	return []exam.SectionScore{{Name: "Section A", Right: aRight, Counted: aCounted}, {Name: "Section B", Right: bRight, Counted: bCounted}}
}

// Flagging a paper question voids it: every sitting of the paper is scored
// without it, new sittings leave it out, its look-alike is flagged, and the
// hits its sitting answers caused are undone.
func TestFlagPaperQuestionVoids(t *testing.T) {
	v := newVoiding(t)
	q2, q4 := v.qs[1], v.qs[3]
	// The first sitting misses questions 2 and 4 on the options m and other
	// tag, a hit each, and its debrief writes a look-alike of each miss.
	first := v.start(t, map[int][]int{1: {0}, 2: {1}, 3: {0, 1}, 4: {2}, 5: {0}})
	v.submit(t, first)
	job, err := v.st.LatestDebriefJob(ctx, first)
	if err != nil || job == nil {
		t.Fatalf("%+v %v", job, err)
	}
	las, _, err := v.st.ApplyDebrief(ctx, first, job.ID, "Read the qualifiers first.", nil, []store.DebriefLookAlike{
		{MirrorsID: q2.ID, SubtopicID: q2.SubtopicID, Question: lookAlike("A look-alike of question 2?")},
		{MirrorsID: q4.ID, SubtopicID: q4.SubtopicID, Question: lookAlike("A look-alike of question 4?")},
	}, nil, v.at)
	if err != nil || len(las) != 2 {
		t.Fatalf("%+v %v", las, err)
	}
	// The resit misses question 2 the same way: m's second hit.
	v.at = v.at.Add(time.Hour)
	resit := v.start(t, map[int][]int{1: {0}, 2: {1}, 3: {0, 1}, 4: {0}, 5: {0}})
	v.submit(t, resit)

	cases := []struct {
		name          string
		id            int64
		before, after score
	}{
		{"the first sitting", first, score{3, 5, 60, 0, sections(2, 3, 1, 2)}, score{3, 4, 75, 1, sections(2, 2, 1, 2)}},
		{"the resit", resit, score{4, 5, 80, 0, sections(2, 3, 2, 2)}, score{4, 4, 100, 1, sections(2, 2, 2, 2)}},
	}
	for _, c := range cases {
		if got := scoreOf(v.view(t, c.id).Results); !reflect.DeepEqual(got, c.before) {
			t.Fatalf("%s before the flag: %+v, want %+v", c.name, got, c.before)
		}
	}
	if m, _ := v.st.Mistake(ctx, v.m.ID); m.Hits != 2 {
		t.Fatalf("m before the flag: %+v", m)
	}
	if n := v.sittingEvents(t, q2.ID); n != 2 {
		t.Fatalf("%d events on question 2's sitting answers before the flag, want 2", n)
	}

	if err := v.st.FlagQuestion(ctx, q2.ID); err != nil {
		t.Fatal(err)
	}

	// Both sittings are scored out of one fewer, and so is question 2's section.
	for _, c := range cases {
		got := v.view(t, c.id)
		if s := scoreOf(got.Results); !reflect.DeepEqual(s, c.after) {
			t.Fatalf("%s after the flag: %+v, want %+v", c.name, s, c.after)
		}
		for i, q := range got.Questions {
			if q.Voided != (i == 1) {
				t.Fatalf("%s, question %d: voided %v", c.name, i+1, q.Voided)
			}
		}
	}
	ev, err := v.exams.Exam(ctx, v.ex.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := ev.Papers[0]
	if p.Questions != 5 || p.Voided != 1 || len(p.Sittings) != 2 {
		t.Fatalf("the paper %+v", p)
	}
	for i, want := range []exam.SittingBrief{{ID: resit, Right: 4, Counted: 4, Percent: 100}, {ID: first, Right: 3, Counted: 4, Percent: 75}} {
		if s := p.Sittings[i]; s.ID != want.ID || s.Right != want.Right || s.Counted != want.Counted || s.Percent != want.Percent {
			t.Fatalf("the paper's sitting %d: %+v, want %+v", i+1, s, want)
		}
	}

	// A new sitting leaves it out: question 1 of 4.
	next := v.view(t, v.start(t, nil))
	var got []int64
	for i, q := range next.Questions {
		if q.Position != i+1 {
			t.Fatalf("a new sitting's question %d is at position %d", i+1, q.Position)
		}
		got = append(got, q.QuestionID)
	}
	if want := []int64{v.qs[0].ID, v.qs[2].ID, v.qs[3].ID, v.qs[4].ID}; !slices.Equal(got, want) {
		t.Fatalf("a new sitting asks %v, want %v", got, want)
	}

	// Its look-alike is flagged; question 4's stays.
	if q, _ := v.st.Question(ctx, las[0].ID); q.Status != "flagged" {
		t.Fatalf("question 2's look-alike is %s", q.Status)
	}
	if q, _ := v.st.Question(ctx, las[1].ID); q.Status != "active" {
		t.Fatalf("question 4's look-alike is %s", q.Status)
	}
	if got, err := v.st.SittingLookAlikes(ctx, first); err != nil || !slices.Equal(ids(got), []int64{las[1].ID}) {
		t.Fatalf("the first sitting's look-alikes %v, %v", ids(got), err)
	}

	// The hits both sittings' answers to it caused are undone; other's hit,
	// from question 4, stays.
	if m, _ := v.st.Mistake(ctx, v.m.ID); m.Hits != 0 || m.Status != "active" || m.Stage != 0 || m.DueAt == nil || !m.DueAt.Equal(v.m.CreatedAt) {
		t.Fatalf("m after the flag: %+v, want it as it was created", m)
	}
	if n := v.sittingEvents(t, q2.ID); n != 0 {
		t.Fatalf("%d events left on question 2's sitting answers", n)
	}
	if m, _ := v.st.Mistake(ctx, v.other.ID); m.Hits != 1 || m.Status != "active" {
		t.Fatalf("other after the flag: %+v", m)
	}
}

// A question flagged while a resit is open stays in the resit's questions,
// and once the resit is submitted it's voided and not counted.
func TestVoidWhileResitOpen(t *testing.T) {
	v := newVoiding(t)
	q2 := v.qs[1]
	// The first sitting gets question 2 right while m is due, which moves m on.
	first := v.start(t, map[int][]int{1: {0}, 2: {0}, 3: {0, 1}, 4: {0}, 5: {0}})
	v.submit(t, first)
	if m, _ := v.st.Mistake(ctx, v.m.ID); m.Stage != 1 {
		t.Fatalf("m after the first sitting: %+v", m)
	}
	v.at = v.at.Add(time.Hour)
	resit := v.start(t, map[int][]int{1: {0}})

	if err := v.st.FlagQuestion(ctx, q2.ID); err != nil {
		t.Fatal(err)
	}
	// The clear the first sitting's answer caused is undone.
	if m, _ := v.st.Mistake(ctx, v.m.ID); m.Status != "active" || m.Stage != 0 || m.Hits != 0 || m.DueAt == nil || !m.DueAt.Equal(v.m.CreatedAt) {
		t.Fatalf("m after the flag: %+v, want it as it was created", m)
	}
	open := v.view(t, resit)
	if open.Submitted || len(open.Questions) != 5 || open.Questions[1].QuestionID != q2.ID || open.Questions[1].Stem != q2.Stem {
		t.Fatalf("the open resit %+v", open)
	}

	// The learner still answers it, on the option m tags.
	v.tick(t, resit, map[int][]int{2: {1}, 3: {0, 1}, 4: {0}, 5: {2}})
	got := v.submit(t, resit)
	if s, want := scoreOf(got.Results), (score{3, 4, 75, 1, sections(2, 2, 1, 2)}); !reflect.DeepEqual(s, want) {
		t.Fatalf("the resit's score %+v, want %+v", s, want)
	}
	if q := got.Questions[1]; !q.Voided || q.Correct || !slices.Equal(q.Chosen, []int{1}) {
		t.Fatalf("question 2 in the resit's results: %+v", q)
	}
	answers, err := v.st.SittingAnswers(ctx, resit)
	if err != nil || answers[1].Correct != nil {
		t.Fatalf("question 2's answer %+v, %v: a voided question gets no verdict", answers[1], err)
	}
	if n := v.sittingEvents(t, q2.ID); n != 0 {
		t.Fatalf("%d events on question 2's sitting answers", n)
	}
	if m, _ := v.st.Mistake(ctx, v.m.ID); m.Hits != 0 {
		t.Fatalf("the voided question hit m: %+v", m)
	}
}

// Flagging a missed question puts the debrief's new mistake for it back to
// watching with no hits: the hit on the miss, and one its look-alike's answer
// caused, are undone. Another miss's mistake and look-alike stay.
func TestFlagRevertsDebriefMistake(t *testing.T) {
	st, _ := storetest.Open(t)
	ex := paperExam(t, st)
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	s, answers, job := debriefed(t, st, papers[0], qs, now, 2, 4)
	ms := []store.DebriefMistake{
		{Key: "c1:n1", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: "a read replica takes writes", Correction: "only the primary takes writes"},
		{Key: "c1:n2", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: "a bigger instance is always faster", Correction: "measure it first"},
	}
	las := []store.DebriefLookAlike{
		{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("A look-alike of question 2?", "c1:n1")},
		{MirrorsID: qs[3].ID, SubtopicID: qs[3].SubtopicID, Question: lookAlike("A look-alike of question 4?", "c1:n2")},
	}
	at := s.SubmittedAt.Add(5 * time.Minute)
	added, dropped, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.", ms, las, nil, at)
	if err != nil || len(dropped) != 0 || len(added) != 2 {
		t.Fatalf("added %d, dropped %+v, %v", len(added), dropped, err)
	}
	mistake := func(belief string) store.Mistake {
		t.Helper()
		got, _ := st.Mistakes(ctx, ex.TopicID)
		for _, m := range got {
			if m.Belief == belief {
				return m
			}
		}
		t.Fatalf("no mistake %q in %+v", belief, got)
		return store.Mistake{}
	}
	second, fourth := mistake(ms[0].Belief), mistake(ms[1].Belief)
	if second.Source != "exam" || second.Status != "active" || second.Hits != 1 || fourth.Status != "active" || fourth.Hits != 1 {
		t.Fatalf("the debrief's mistakes: %+v, %+v", second, fourth)
	}

	// A drill shows question 2's look-alike, and the learner picks the option
	// tagged with that miss's mistake: a second hit.
	drillAt := at.Add(time.Hour)
	quizID := newQuiz(t, st, ex.TopicID, drillAt)
	show(t, st, quizID, added[0].ID, 1, drillAt)
	if _, _, err := st.ApplyAnswer(ctx, quizID, 1, drillAt, func(a store.AnswerState) (store.AnswerUpdate, error) {
		return store.AnswerUpdate{Chosen: []int{1}, Correct: false, ThetaAfter: a.Rating.Theta, BAfter: a.Question.B,
			Mistakes: []store.MistakeChange{{ID: second.ID, State: mistakes.Hit(drillAt), Event: mistakes.HitEvent}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if m := mistake(ms[0].Belief); m.Hits != 2 {
		t.Fatalf("after the look-alike's hit: %+v", m)
	}

	if err := st.FlagQuestion(ctx, qs[1].ID); err != nil {
		t.Fatal(err)
	}
	if m := mistake(ms[0].Belief); m.Status != "watching" || m.Hits != 0 || m.Stage != 0 || m.DueAt != nil {
		t.Fatalf("question 2's mistake after the flag: %+v, want watching with no hits", m)
	}
	if q, _ := st.Question(ctx, added[0].ID); q.Status != "flagged" {
		t.Fatalf("question 2's look-alike is %s", q.Status)
	}
	if m := mistake(ms[1].Belief); m.Status != "active" || m.Hits != 1 {
		t.Fatalf("question 4's mistake after the flag: %+v", m)
	}
	if q, _ := st.Question(ctx, added[1].ID); q.Status != "active" {
		t.Fatalf("question 4's look-alike is %s", q.Status)
	}
}
