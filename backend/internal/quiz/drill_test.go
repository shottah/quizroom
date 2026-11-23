package quiz_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/picker"
	"quizroom/internal/quiz"
	"quizroom/internal/rating"
	"quizroom/internal/store"
)

// missed is a submitted sitting of EX-100 paper 1 that missed all five of its
// questions, with its debrief job queued, and the exam service it was sat
// through.
type missed struct {
	sittingID, jobID int64
	paper            []store.Question // by position
	exams            *exam.Service
}

// fourOptions are a single-answer question's options: option 0 is right.
func fourOptions() []format.Option {
	return []format.Option{
		{Text: "right", Correct: true, Explanation: "why it's right"},
		{Text: "wrong 1", Explanation: "why 1 is wrong"},
		{Text: "wrong 2", Explanation: "why 2 is wrong"},
		{Text: "wrong 3", Explanation: "why 3 is wrong"},
	}
}

// sitMissing sets EX-100 up in Docker with one paper of five single-answer
// questions, sits it with nothing ticked and presses Submit an hour later.
func sitMissing(t *testing.T, st *store.Store, c *clock) missed {
	t.Helper()
	e := format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		DifficultyMin: 4, DifficultyMax: 8, Sections: []format.NewExamSection{{Name: "Section A", Questions: 5, Covers: "Compose"}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, c.now()); err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, topicID(t, st, "docker"))
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	var pq []store.PaperQuestion
	for i := range 5 {
		pq = append(pq, store.PaperQuestion{SectionID: exams[0].Sections[0].ID, Position: i + 1, Question: format.Question{
			Topic: "docker", Subtopic: "compose", Kind: format.Single, Difficulty: 5,
			Stem: fmt.Sprintf("Paper 1, question %d: which option meets the requirements?", i+1), Options: fourOptions()}})
	}
	if _, err := st.StorePaper(ctx, exams[0].ID, 0, pq, c.now()); err != nil {
		t.Fatal(err)
	}
	papers, err := st.ExamPapers(ctx, exams[0].ID)
	if err != nil || len(papers) != 1 {
		t.Fatalf("%v %+v", err, papers)
	}
	m := missed{exams: &exam.Service{St: st, Now: c.now, Rand: rand.New(rand.NewPCG(7, 7))}}
	if m.paper, err = st.PaperQuestions(ctx, papers[0].ID); err != nil || len(m.paper) != 5 {
		t.Fatalf("%v %+v", err, m.paper)
	}
	started, err := m.exams.StartSitting(ctx, papers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	c.tick(time.Hour)
	if _, err := m.exams.Submit(ctx, started.SittingID, false); err != nil {
		t.Fatal(err)
	}
	job, err := st.LatestDebriefJob(ctx, started.SittingID)
	if err != nil || job == nil {
		t.Fatalf("debrief job %+v, %v", job, err)
	}
	m.sittingID, m.jobID = started.SittingID, job.ID
	c.tick(5 * time.Minute)
	return m
}

// debrief stores the sitting's debrief with a look-alike of each paper
// position given, in that order, at the given difficulty, and returns the
// look-alikes as stored.
func (m missed) debrief(t *testing.T, st *store.Store, at time.Time, difficulty int, positions ...int) []store.Question {
	t.Helper()
	var las []store.DebriefLookAlike
	for _, p := range positions {
		q := m.paper[p-1]
		las = append(las, store.DebriefLookAlike{MirrorsID: q.ID, SubtopicID: q.SubtopicID, Question: format.Question{
			Topic: "docker", Subtopic: "compose", Kind: format.Single, Difficulty: difficulty,
			Stem: fmt.Sprintf("A look-alike of question %d: which option meets the new requirements?", p), Options: fourOptions()}})
	}
	added, dropped, err := st.ApplyDebrief(ctx, m.sittingID, m.jobID, "Read the qualifiers first.", nil, las, nil, at)
	if err != nil || len(dropped) != 0 || len(added) != len(las) {
		t.Fatalf("added %d, dropped %+v, %v", len(added), dropped, err)
	}
	return added
}

// results are the sitting's results as its page shows them.
func (m missed) results(t *testing.T) exam.Results {
	t.Helper()
	v, err := m.exams.Sitting(ctx, m.sittingID)
	if err != nil || v.Results == nil {
		t.Fatalf("%+v %v", v, err)
	}
	return *v.Results
}

func TestDrillAsksExactlyUnansweredLookAlikes(t *testing.T) {
	svc, st, c := setup(t)
	docker := topicID(t, st, "docker")
	m := sitMissing(t, st, c)
	// Look-alikes of questions 4, 1 and 3, written in that order.
	las := m.debrief(t, st, c.now(), 3, 4, 1, 3)
	la4, la1, la3 := las[0], las[1], las[2]

	// A practice quiz answered question 3's look-alike, then showed question
	// 4's and was left there.
	practice, err := st.CreateQuiz(ctx, store.Quiz{TopicID: docker, Length: 5, Target: 0.75, StartedAt: c.now(),
		SkillBefore: rating.StartSkill, MistakeSlots: []int{}, Kind: quiz.Practice})
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []int64{la3.ID, la4.ID} {
		if _, err := st.InsertShown(ctx, store.Answer{QuizID: practice, Position: i + 1, QuestionID: id, Slot: "rating",
			OptionOrder: []int{0, 1, 2, 3}, ShownAt: c.now(), P: 0.75}); err != nil {
			t.Fatal(err)
		}
		c.tick(time.Minute)
		if i == 0 {
			if _, err := svc.Answer(ctx, practice, 1, []int{0}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if r := m.results(t); r.LookAlikes != 3 || r.DrillLeft != 2 {
		t.Fatalf("before the drill: %d look-alikes, %d left to drill; want 3 and 2", r.LookAlikes, r.DrillLeft)
	}

	started, err := svc.StartDrill(ctx, m.sittingID)
	if err != nil || started.QuizID == 0 || started.Kind != quiz.Drill || started.Length != 2 {
		t.Fatalf("started %+v, %v", started, err)
	}
	r, _ := st.Rating(ctx, docker)
	z, err := st.Quiz(ctx, started.QuizID)
	if err != nil || z.Kind != "drill" || z.TopicID != docker || z.Length != 2 || z.SittingID == nil || *z.SittingID != m.sittingID ||
		!slices.Equal(z.DrillIDs, []int64{la1.ID, la4.ID}) || len(z.MistakeSlots) != 0 || z.ThetaBefore == nil || *z.ThetaBefore != r.Theta ||
		z.Target != 0.75 || z.FinishedAt != nil {
		t.Fatalf("the drill quiz %+v, %v; want look-alikes %d then %d", z, err, la1.ID, la4.ID)
	}

	// Asked in the paper order of the misses they mirror, each answer is fed
	// back and moves the topic's rating as in practice. Question 4's look-alike
	// was shown before, so it's a repeat.
	for i, step := range []struct {
		id            int64
		chosen        []int
		right, repeat bool
		finished      bool
		left          int
	}{
		{id: la1.ID, chosen: []int{0}, right: true, left: 1},
		{id: la4.ID, chosen: []int{1}, repeat: true, finished: true, left: 0},
	} {
		pos := i + 1
		before, _ := st.Rating(ctx, docker)
		q, _ := st.Question(ctx, step.id)
		next, err := svc.Next(ctx, started.QuizID)
		if err != nil || next.Done || next.Kind != quiz.Drill || next.Position != pos || next.Length != 2 || next.Thin ||
			next.Question == nil || next.Question.ID != step.id {
			t.Fatalf("question %d: %+v, %v; want look-alike %d", pos, next, err, step.id)
		}
		res, err := svc.Answer(ctx, started.QuizID, pos, step.chosen)
		if err != nil {
			t.Fatal(err)
		}
		want := rating.Apply(before.Theta, q.B, 0.25, before.N, q.N, step.right, step.repeat)
		if res.Correct != step.right || !slices.Equal(res.CorrectIDs, []int{0}) || len(res.Options) != 4 || !near(res.P, want.P) ||
			res.EloBefore != rating.Elo(before.Theta) || res.EloAfter != rating.Elo(want.Theta) || res.Finished != step.finished {
			t.Fatalf("answer %d: %+v", pos, res)
		}
		for _, o := range res.Options {
			if o.Explanation == "" || o.Chosen != slices.Contains(step.chosen, o.ID) || o.Correct != (o.ID == 0) {
				t.Fatalf("answer %d's feedback: %+v", pos, res.Options)
			}
		}
		if after, _ := st.Rating(ctx, docker); after.N != before.N+1 || !near(after.Theta, want.Theta) || after.Theta == before.Theta {
			t.Fatalf("answer %d: rating %+v → %+v, want θ %v", pos, before, after, want.Theta)
		}
		answers, _ := st.QuizAnswers(ctx, started.QuizID)
		if a := answers[i]; a.Slot != "rating" || a.SlotMistakeID != nil || a.Repeat != step.repeat || !near(a.P, rating.Predict(before.Theta, q.B, 0.25)) {
			t.Fatalf("answer %d is stored as %+v", pos, a)
		}
		if got := m.results(t).DrillLeft; got != step.left {
			t.Fatalf("after answer %d: %d left to drill, want %d", pos, got, step.left)
		}
	}

	done, err := svc.Next(ctx, started.QuizID)
	if err != nil || !done.Done || done.Question != nil {
		t.Fatalf("after 2 answers: %+v, %v", done, err)
	}
	sum, err := svc.Summary(ctx, started.QuizID)
	if err != nil || sum.Kind != quiz.Drill || sum.Length != 2 || sum.Answered != 2 || sum.Right != 1 || sum.Check != nil ||
		len(sum.Review) != 2 || sum.Review[0].QuestionID != la1.ID || sum.Review[1].QuestionID != la4.ID {
		t.Fatalf("summary %+v, %v", sum, err)
	}
	if r := m.results(t); r.LookAlikes != 3 || r.DrillLeft != 0 {
		t.Fatalf("after the drill: %d look-alikes, %d left to drill", r.LookAlikes, r.DrillLeft)
	}
}

// A drill asks look-alikes whatever their difficulty, so none is "outside
// your usual range".
func TestDrillNeverThin(t *testing.T) {
	svc, st, c := setup(t)
	m := sitMissing(t, st, c)
	m.debrief(t, st, c.now(), 10, 2)
	started, err := svc.StartDrill(ctx, m.sittingID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := svc.Next(ctx, started.QuizID)
	if err != nil || next.Question == nil {
		t.Fatalf("%+v %v", next, err)
	}
	answers, _ := st.QuizAnswers(ctx, started.QuizID)
	if z, _ := st.Quiz(ctx, started.QuizID); len(answers) != 1 || math.Abs(answers[0].P-z.Target) <= picker.FitWindow {
		t.Fatalf("answers %+v: the look-alike must be far from the target %v", answers, z.Target)
	}
	if next.Thin {
		t.Fatal("a drill question is marked as outside the learner's usual range")
	}
	if _, err := svc.Answer(ctx, started.QuizID, 1, []int{0}); err != nil {
		t.Fatal(err)
	}
	if sum, err := svc.Summary(ctx, started.QuizID); err != nil || sum.OffLevel != 0 || sum.Answered != 1 {
		t.Fatalf("summary %+v, %v; want no off-level answers", sum, err)
	}
}

func TestStartDrillNothingLeft(t *testing.T) {
	svc, st, c := setup(t)
	m := sitMissing(t, st, c)
	docker := topicID(t, st, "docker")
	// The debrief hasn't written any look-alikes yet.
	_, err := svc.StartDrill(ctx, m.sittingID)
	if !errors.Is(err, quiz.ErrNothingToDrill) || err.Error() != "nothing left to drill: you've answered every look-alike from this sitting" {
		t.Fatalf("no look-alikes: %v, want ErrNothingToDrill", err)
	}
	// Every look-alike has been answered.
	m.debrief(t, st, c.now(), 3, 1)
	started, err := svc.StartDrill(ctx, m.sittingID)
	if err != nil || started.Length != 1 {
		t.Fatalf("%+v %v", started, err)
	}
	play(t, svc, c, started.QuizID, 1)
	if _, err := svc.StartDrill(ctx, m.sittingID); !errors.Is(err, quiz.ErrNothingToDrill) {
		t.Fatalf("all drilled: %v, want ErrNothingToDrill", err)
	}
	if qs, _ := st.TopicQuizzes(ctx, docker, 10); len(qs) != 1 || qs[0].ID != started.QuizID {
		t.Fatalf("quizzes %+v: a refused drill stores none", qs)
	}
	if _, err := svc.StartDrill(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an unknown sitting: %v, want ErrNotFound", err)
	}
}

// Flagging a paper question mid-drill voids its look-alike, which the drill
// then skips, finishing after the rest.
func TestDrillSkipsFlaggedLookAlike(t *testing.T) {
	svc, st, c := setup(t)
	m := sitMissing(t, st, c)
	las := m.debrief(t, st, c.now(), 3, 1, 2, 3)
	started, err := svc.StartDrill(ctx, m.sittingID)
	if err != nil || started.Length != 3 {
		t.Fatalf("%+v %v", started, err)
	}
	if next, err := svc.Next(ctx, started.QuizID); err != nil || next.Question == nil || next.Question.ID != las[0].ID {
		t.Fatalf("question 1: %+v, %v", next, err)
	}
	if _, err := svc.Answer(ctx, started.QuizID, 1, []int{0}); err != nil {
		t.Fatal(err)
	}

	if err := svc.Flag(ctx, m.paper[1].ID); err != nil {
		t.Fatal(err)
	}
	if q, _ := st.Question(ctx, las[1].ID); q.Status != "flagged" {
		t.Fatalf("question 2's look-alike is %s after flagging question 2", q.Status)
	}
	next, err := svc.Next(ctx, started.QuizID)
	if err != nil || next.Done || next.Position != 2 || next.Question == nil || next.Question.ID != las[2].ID {
		t.Fatalf("after the flag: %+v, %v; want question 3's look-alike at position 2", next, err)
	}
	if res, err := svc.Answer(ctx, started.QuizID, 2, []int{0}); err != nil || res.Finished {
		t.Fatalf("%+v %v", res, err)
	}
	done, err := svc.Next(ctx, started.QuizID)
	if err != nil || !done.Done || done.Question != nil || done.Position != 2 {
		t.Fatalf("after the rest: %+v, %v", done, err)
	}
	if z, _ := st.Quiz(ctx, started.QuizID); z.FinishedAt == nil {
		t.Fatal("the drill didn't finish")
	}
	answers, _ := st.QuizAnswers(ctx, started.QuizID)
	if len(answers) != 2 || answers[0].QuestionID != las[0].ID || answers[1].QuestionID != las[2].ID {
		t.Fatalf("answers %+v", answers)
	}
	if sum, err := svc.Summary(ctx, started.QuizID); err != nil || sum.Answered != 2 || sum.Length != 3 {
		t.Fatalf("summary %+v, %v", sum, err)
	}
	if r := m.results(t); r.LookAlikes != 2 || r.DrillLeft != 0 {
		t.Fatalf("results: %d look-alikes, %d left to drill; want 2 and 0", r.LookAlikes, r.DrillLeft)
	}
}

func TestStartDrillResumesUnfinishedDrill(t *testing.T) {
	svc, st, c := setup(t)
	m := sitMissing(t, st, c)
	m.debrief(t, st, c.now(), 3, 1, 2)
	first, err := svc.StartDrill(ctx, m.sittingID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.StartDrill(ctx, m.sittingID)
	if err != nil || second.QuizID != first.QuizID || second.Length != first.Length || second.Kind != quiz.Drill {
		t.Fatalf("second start %+v, %v; want the first drill %+v", second, err, first)
	}
	// No second drill was created: the next quiz made gets the following ID.
	other, err := st.CreateQuiz(ctx, store.Quiz{TopicID: topicID(t, st, "docker"), Length: 1, Target: 0.75, StartedAt: c.now(),
		SkillBefore: rating.StartSkill, MistakeSlots: []int{}, Kind: quiz.Practice})
	if err != nil || other != first.QuizID+1 {
		t.Fatalf("next quiz ID %d, %v; want %d", other, err, first.QuizID+1)
	}
}
