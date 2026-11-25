package exam_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/mistakes"
	"quizroom/internal/quiz"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

var ctx = context.Background()

// setUp stores EX-100 in Docker (sections of 3 and 2 questions) and, when
// asked for, more exams with the given section counts.
func setUp(t *testing.T, more ...[]int) (*store.Store, []store.Exam) {
	t.Helper()
	st := storetest.New(t)
	rubrics := append([][]int{{3, 2}}, more...)
	for i, counts := range rubrics {
		e := format.NewExam{Topic: "docker", Code: "EX-" + string(rune('1'+i)) + "00", Name: "Example Certification", Minutes: 130,
			PassMark: 720, PassScale: 1000, Choose: 1, DifficultyMin: 4, DifficultyMax: 8}
		for j, n := range counts {
			e.Sections = append(e.Sections, format.NewExamSection{Name: "Section " + string(rune('A'+j)), Questions: n, Covers: "Images"})
		}
		if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	docker, _ := st.TopicBySlug(ctx, "docker")
	exams, err := st.TopicExams(ctx, docker.ID)
	if err != nil || len(exams) != len(rubrics) {
		t.Fatalf("%v %+v", err, exams)
	}
	return st, exams
}

func TestWritePaperRefusedWhileWriting(t *testing.T) {
	st, exams := setUp(t, []int{5})
	svc := &exam.Service{St: st}
	first, err := svc.WritePaper(ctx, exams[0].ID)
	if err != nil || first == 0 {
		t.Fatalf("job %d, %v", first, err)
	}
	if _, err := svc.WritePaper(ctx, exams[0].ID); !errors.Is(err, exam.ErrWriting) || err.Error() != "Claude is already writing a paper for this exam" {
		t.Fatalf("second press while queued: %v", err)
	}
	if j, _ := st.ClaimJob(ctx); j == nil || j.ID != first {
		t.Fatalf("claimed %+v", j)
	}
	if _, err := svc.WritePaper(ctx, exams[0].ID); !errors.Is(err, exam.ErrWriting) {
		t.Fatalf("second press while running: %v", err)
	}
	if other, err := svc.WritePaper(ctx, exams[1].ID); err != nil || other == first {
		t.Fatalf("another exam's paper: job %d, %v", other, err)
	}
	if err := st.FailJob(ctx, first, "Claude stopped"); err != nil {
		t.Fatal(err)
	}
	if again, err := svc.WritePaper(ctx, exams[0].ID); err != nil || again == first {
		t.Fatalf("a press after the job ended: job %d, %v", again, err)
	}
}

func TestWritePaperQueuesRequestCard(t *testing.T) {
	st, exams := setUp(t, []int{5})
	svc := &exam.Service{St: st}
	id, err := svc.WritePaper(ctx, exams[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := st.ChatHistory(ctx, 1)
	if len(h) != 1 {
		t.Fatalf("history %+v", h)
	}
	if m := h[0]; m.Role != "user" || m.Kind != "request" || m.JobID == nil || *m.JobID != id ||
		m.Text != "You asked Claude to write EX-100 paper 1: 5 questions in 2 sections." {
		t.Fatalf("card %+v", m)
	}
	j, _ := st.Job(ctx, id)
	if j.Status != "queued" || j.Request.Kind != store.JobPaper || j.Request.ExamID != exams[0].ID || j.Request.Text != "" {
		t.Fatalf("job %+v", j)
	}

	if _, err := svc.WritePaper(ctx, exams[1].ID); err != nil {
		t.Fatal(err)
	}
	if h, _ := st.ChatHistory(ctx, 1); h[0].Text != "You asked Claude to write EX-200 paper 1: 5 questions in 1 section." {
		t.Fatalf("card %q", h[0].Text)
	}
	if _, err := svc.WritePaper(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown exam: %v", err)
	}
}

// t0 is when the sitting tests start.
var t0 = time.Date(2026, 11, 18, 20, 0, 0, 0, time.UTC)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// fixture is EX-100 in Docker (130 minutes: Section A of 3 questions and
// Section B of 2, one of them Choose-N) and its papers, on a store whose only
// mistakes are m1 and m2, both active and due before t0, with a service whose
// clock starts at t0.
type fixture struct {
	svc    *exam.Service
	st     *store.Store
	url    string
	clock  *clock
	exam   store.Exam
	papers []store.Paper
	qs     []store.Question // paper 1's questions by position
	m1, m2 store.Mistake
}

func sitUp(t *testing.T, papers int) *fixture {
	t.Helper()
	st, url := storetest.Open(t)
	e := format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		Choose: 1, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario questions.",
		Sections: []format.NewExamSection{{Name: "Section A", Questions: 3, Covers: "Images"}, {Name: "Section B", Questions: 2, Covers: "Compose"}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, t0); err != nil {
		t.Fatal(err)
	}
	docker, err := st.TopicBySlug(ctx, "docker")
	if err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, docker.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	f := &fixture{st: st, url: url, clock: &clock{t: t0}, exam: exams[0]}
	f.svc = &exam.Service{St: st, Now: f.clock.now, Rand: rand.New(rand.NewPCG(7, 7))}
	var ms []store.Mistake
	for _, belief := range []string{"depends_on waits until a service is ready", "a bind mount copies the files in"} {
		m, _, err := st.AddMistake(ctx, "docker", "compose", belief, "Not so.", mistakes.Chat, t0.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, m)
	}
	f.m1, f.m2 = ms[0], ms[1]
	for range papers {
		f.addPaper(t)
	}
	return f
}

// addPaper stores the exam's next paper. Questions 1, 3 and 5 are in Section A
// and 2 and 4 in Section B. Option 0 is right, except on question 3, a Choose
// TWO whose options 0 and 1 are right. m1 tags question 2's wrong option 1,
// and m2 question 4's.
func (f *fixture) addPaper(t *testing.T) {
	t.Helper()
	a, b := f.exam.Sections[0].ID, f.exam.Sections[1].ID
	n := len(f.papers) + 1
	var qs []store.PaperQuestion
	for i, sec := range []int64{a, b, a, b, a} {
		q := format.Question{Topic: "docker", Subtopic: "compose", Kind: format.Single, Difficulty: 5,
			Stem: fmt.Sprintf("Paper %d, question %d: which option meets the requirements?", n, i+1),
			Options: []format.Option{
				{Text: "right", Correct: true, Explanation: "why it's right"},
				{Text: "wrong 1", Explanation: "why 1 is wrong"},
				{Text: "wrong 2", Explanation: "why 2 is wrong"},
				{Text: "wrong 3", Explanation: "why 3 is wrong"},
			}}
		switch i + 1 {
		case 2:
			q.Options[1].Mistake = fmt.Sprintf("m%d", f.m1.ID)
		case 3:
			q.Kind = format.Choose
			q.Options = []format.Option{
				{Text: "right 1", Correct: true, Explanation: "why it's right"},
				{Text: "right 2", Correct: true, Explanation: "why it's right too"},
				{Text: "wrong 1", Explanation: "why 1 is wrong"},
				{Text: "wrong 2", Explanation: "why 2 is wrong"},
				{Text: "wrong 3", Explanation: "why 3 is wrong"},
			}
		case 4:
			q.Options[1].Mistake = fmt.Sprintf("m%d", f.m2.ID)
		}
		qs = append(qs, store.PaperQuestion{SectionID: sec, Position: i + 1, Question: q})
	}
	if _, err := f.st.StorePaper(ctx, f.exam.ID, 0, qs, t0); err != nil {
		t.Fatal(err)
	}
	papers, err := f.st.ExamPapers(ctx, f.exam.ID)
	if err != nil || len(papers) != n {
		t.Fatalf("%v %+v", err, papers)
	}
	f.papers = papers
	if f.qs, err = f.st.PaperQuestions(ctx, papers[0].ID); err != nil || len(f.qs) != 5 {
		t.Fatalf("%v %+v", err, f.qs)
	}
}

// start starts a sitting of paper number n.
func (f *fixture) start(t *testing.T, n int) int64 {
	t.Helper()
	s, err := f.svc.StartSitting(ctx, f.papers[n-1].ID)
	if err != nil {
		t.Fatal(err)
	}
	return s.SittingID
}

func (f *fixture) save(t *testing.T, id int64, position int, chosen ...int) {
	t.Helper()
	if _, err := f.svc.SaveAnswer(ctx, id, position, chosen, false); err != nil {
		t.Fatalf("saving %v at %d: %v", chosen, position, err)
	}
}

func (f *fixture) view(t *testing.T, id int64) exam.SittingView {
	t.Helper()
	v, err := f.svc.Sitting(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// events are the hits and clears linked to a sitting's answers, in the order
// they were recorded, as "hit m3 at 2".
func (f *fixture) events(t *testing.T, sittingID int64) []string {
	t.Helper()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT e.kind, e.mistake_id, a.position, e.answer_id IS NULL FROM mistake_events e
		JOIN sitting_answers a ON a.id = e.sitting_answer_id WHERE a.sitting_id = $1 ORDER BY e.id`, sittingID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var kind string
		var mistake int64
		var position int
		var noQuizAnswer bool
		if err := rows.Scan(&kind, &mistake, &position, &noQuizAnswer); err != nil {
			t.Fatal(err)
		}
		if !noQuizAnswer {
			t.Fatalf("a sitting's %s of m%d is linked to a quiz answer too", kind, mistake)
		}
		out = append(out, fmt.Sprintf("%s m%d at %d", kind, mistake, position))
	}
	return out
}

func ids(opts []quiz.ShownOption) []int {
	out := []int{}
	for _, o := range opts {
		out = append(out, o.ID)
	}
	return out
}

func TestStartSittingOneOpen(t *testing.T) {
	f := sitUp(t, 2)
	first, err := f.svc.StartSitting(ctx, f.papers[0].ID)
	if err != nil || first.SittingID == 0 {
		t.Fatalf("%+v %v", first, err)
	}
	if v := f.view(t, first.SittingID); v.Resit || v.Paper != 1 || len(v.Questions) != 5 || !v.StartedAt.Equal(t0) ||
		!v.Deadline.Equal(t0.Add(130*time.Minute)) {
		t.Fatalf("first sitting %+v", v)
	}
	for _, p := range f.papers {
		if _, err := f.svc.StartSitting(ctx, p.ID); !errors.Is(err, store.ErrSittingOpen) {
			t.Fatalf("starting paper %d with a sitting open: %v", p.Number, err)
		}
	}
	if _, err := f.svc.Submit(ctx, first.SittingID, false); err != nil {
		t.Fatal(err)
	}
	resit := f.start(t, 1)
	if v := f.view(t, resit); !v.Resit || v.Paper != 1 {
		t.Fatalf("resit %+v", v)
	}
	if _, err := f.svc.Submit(ctx, resit, false); err != nil {
		t.Fatal(err)
	}
	other := f.start(t, 2)
	if v := f.view(t, other); v.Resit || v.Paper != 2 {
		t.Fatalf("paper 2 has never been sat: %+v", v)
	}
	if _, err := f.svc.Submit(ctx, other, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.StartSitting(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown paper: %v", err)
	}
}

func TestSittingHidesKeyAndKeepsOrder(t *testing.T) {
	f := sitUp(t, 1)
	id := f.start(t, 1)
	f.save(t, id, 2, 1)
	first := f.view(t, id)
	if first.ID != id || first.ExamID != f.exam.ID || first.Exam != "EX-100" || first.ExamName != "Example Certification" ||
		first.Topic != "docker" || first.TopicName != "Docker" || first.Paper != 1 || first.Minutes != 130 ||
		first.Resit || first.Submitted || first.TimedOut || first.Results != nil || len(first.Questions) != 5 ||
		!first.StartedAt.Equal(t0) || !first.Deadline.Equal(t0.Add(130*time.Minute)) || !first.Now.Equal(t0) {
		t.Fatalf("sitting %+v", first)
	}
	answers, err := f.st.SittingAnswers(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	shuffled := false
	for i, q := range first.Questions {
		src := f.qs[i]
		if q.Position != i+1 || q.QuestionID != src.ID || q.Stem != src.Stem || q.Kind != src.Kind {
			t.Fatalf("question %d: %+v", i+1, q)
		}
		if q.Review == nil || len(q.Review) != 0 || q.Section != "" || q.Subtopic != "" || q.Correct || q.Voided || q.Dispute != "" {
			t.Fatalf("question %d shows results before the sitting is submitted: %+v", i+1, q)
		}
		order := ids(q.Options)
		if !slices.Equal(order, answers[i].OptionOrder) || len(order) != len(src.Options) {
			t.Fatalf("question %d shows options %v, but the sitting stored %v", i+1, order, answers[i].OptionOrder)
		}
		for j, o := range q.Options {
			if o.Text != src.Options[o.ID].Text {
				t.Fatalf("question %d option %d: %+v", i+1, j, o)
			}
			if o.ID != j {
				shuffled = true
			}
		}
	}
	if !shuffled {
		t.Fatal("every question kept its written option order; a sitting shuffles them")
	}
	if q := first.Questions[2]; q.Kind != "choose" || q.Choose != 2 {
		t.Fatalf("the Choose TWO question: %+v", q)
	}
	if q := first.Questions[0]; q.Kind != "single" || q.Choose != 0 || q.Chosen == nil || len(q.Chosen) != 0 || q.Marked {
		t.Fatalf("question 1: %+v", q)
	}
	if q := first.Questions[1]; !slices.Equal(q.Chosen, []int{1}) {
		t.Fatalf("question 2 chosen %v", q.Chosen)
	}
	body, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(body); strings.Contains(s, "explanation") || strings.Contains(s, `"correct":true`) {
		t.Fatalf("the key left the server before submitting: %s", s)
	}

	f.clock.t = t0.Add(time.Minute)
	second := f.view(t, id)
	for i := range first.Questions {
		if a, b := ids(first.Questions[i].Options), ids(second.Questions[i].Options); !slices.Equal(a, b) {
			t.Fatalf("question %d's options moved between reads: %v, then %v", i+1, a, b)
		}
	}
}

func TestSaveAnswerGraceAndTimeUp(t *testing.T) {
	f := sitUp(t, 1)
	id := f.start(t, 1)
	for _, bad := range [][]int{{0, 1, 2}, {9}, {0, 0}} {
		if _, err := f.svc.SaveAnswer(ctx, id, 3, bad, false); !errors.Is(err, quiz.ErrBadChoice) {
			t.Fatalf("ticks %v on the Choose TWO question: %v, want ErrBadChoice", bad, err)
		}
	}
	if _, err := f.svc.SaveAnswer(ctx, id, 1, []int{0, 1}, false); !errors.Is(err, quiz.ErrBadChoice) {
		t.Fatalf("two ticks on a single-answer question: %v, want ErrBadChoice", err)
	}
	saved, err := f.svc.SaveAnswer(ctx, id, 3, []int{1, 0}, false)
	if err != nil || !reflect.DeepEqual(saved, exam.SavedAnswer{Position: 3, Chosen: []int{0, 1}}) {
		t.Fatalf("saved %+v, %v", saved, err)
	}
	f.save(t, id, 1, 0)
	saved, err = f.svc.SaveAnswer(ctx, id, 1, []int{}, false)
	if err != nil || !reflect.DeepEqual(saved, exam.SavedAnswer{Position: 1, Chosen: []int{}}) {
		t.Fatalf("clearing: %+v, %v", saved, err)
	}
	saved, err = f.svc.SaveAnswer(ctx, id, 2, nil, true)
	if err != nil || !reflect.DeepEqual(saved, exam.SavedAnswer{Position: 2, Chosen: []int{}, Marked: true}) {
		t.Fatalf("marking: %+v, %v", saved, err)
	}
	v := f.view(t, id)
	if q := v.Questions[0]; len(q.Chosen) != 0 || q.Marked {
		t.Fatalf("question 1 after clearing: %+v", q)
	}
	if q := v.Questions[1]; len(q.Chosen) != 0 || !q.Marked {
		t.Fatalf("question 2 after marking: %+v", q)
	}
	if q := v.Questions[2]; !slices.Equal(q.Chosen, []int{0, 1}) || q.Marked {
		t.Fatalf("question 3: %+v", q)
	}
	if answers, _ := f.st.SittingAnswers(ctx, id); answers[0].AnsweredAt != nil || answers[2].AnsweredAt == nil {
		t.Fatalf("answered at: %v (cleared), %v (answered)", answers[0].AnsweredAt, answers[2].AnsweredAt)
	}
	if _, err := f.svc.SaveAnswer(ctx, id, 6, []int{0}, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("position 6 of 5: %v", err)
	}
	if _, err := f.svc.SaveAnswer(ctx, 999999, 1, []int{0}, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown sitting: %v", err)
	}

	// A save already on its way when the clock ran out still counts, and a
	// read in that grace doesn't settle the sitting under it.
	f.clock.t = v.Deadline.Add(2 * time.Second)
	if saved, err := f.svc.SaveAnswer(ctx, id, 5, []int{0}, false); err != nil || !slices.Equal(saved.Chosen, []int{0}) {
		t.Fatalf("2 s after the deadline: %+v, %v", saved, err)
	}
	if v := f.view(t, id); v.Submitted {
		t.Fatal("a read within the save grace settled the sitting")
	}
	f.clock.t = v.Deadline.Add(4 * time.Second)
	_, err = f.svc.SaveAnswer(ctx, id, 5, []int{1}, true)
	if !errors.Is(err, exam.ErrTimeUp) || err.Error() != "time's up: this sitting has ended" {
		t.Fatalf("4 s after the deadline: %v, want ErrTimeUp", err)
	}
	if answers, _ := f.st.SittingAnswers(ctx, id); !slices.Equal(answers[4].Chosen, []int{0}) || answers[4].Marked {
		t.Fatalf("a refused save was stored: %+v", answers[4])
	}

	if _, err := f.svc.Submit(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.SaveAnswer(ctx, id, 1, []int{0}, false)
	if !errors.Is(err, exam.ErrSubmitted) || !errors.Is(err, store.ErrSittingClosed) {
		t.Fatalf("after submitting: %v, want ErrSubmitted", err)
	}
}

func TestSubmitScoresAndReleases(t *testing.T) {
	f := sitUp(t, 1)
	ratingBefore, err := f.st.Rating(ctx, f.exam.TopicID)
	if err != nil {
		t.Fatal(err)
	}
	id := f.start(t, 1)
	f.clock.t = t0.Add(20 * time.Minute)
	f.save(t, id, 1, 0)    // right
	f.save(t, id, 2, 1)    // wrong: the option m1 tags
	f.save(t, id, 3, 0, 2) // Choose TWO, half right: wrong
	f.save(t, id, 4, 0)    // right, and m2 is due
	// Question 5 is left unanswered, which is wrong.
	f.clock.t = t0.Add(time.Hour)
	first, err := f.svc.Submit(ctx, id, false)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Submitted || first.TimedOut || first.Results == nil {
		t.Fatalf("submitted %+v", first)
	}
	r := *first.Results
	if r.Right != 2 || r.Counted != 5 || r.Percent != 40 || r.Voided != 0 ||
		!reflect.DeepEqual(r.Sections, []exam.SectionScore{{Name: "Section A", Right: 1, Counted: 3}, {Name: "Section B", Right: 1, Counted: 2}}) ||
		r.UsedSeconds != 3600 || r.PassMark != 720 || r.PassScale != 1000 || r.GuidePercent != 72 || r.LookAlikes != 0 || r.DrillLeft != 0 {
		t.Fatalf("results %+v", r)
	}
	for i, q := range first.Questions {
		section := "Section A"
		if i%2 == 1 {
			section = "Section B"
		}
		if q.Correct != (i == 0 || i == 3) || q.Section != section || q.Subtopic != "Compose" || q.Voided || len(q.Review) != len(q.Options) {
			t.Fatalf("question %d: %+v", i+1, q)
		}
		for j, o := range q.Review {
			if o.ID != q.Options[j].ID || o.Text != f.qs[i].Options[o.ID].Text || o.Correct != f.qs[i].Options[o.ID].Correct || o.Explanation == "" {
				t.Fatalf("question %d's review, in the order shown: %+v", i+1, q.Review)
			}
		}
	}
	for _, o := range first.Questions[1].Review {
		if o.Chosen != (o.ID == 1) || (o.ID == 1) != (o.Mistake == f.m1.Belief) || (o.ID == 1 && !o.OnList) {
			t.Fatalf("question 2's review shows the choice and the mistake it stands for: %+v", first.Questions[1].Review)
		}
	}

	qs, err := f.st.PaperQuestions(ctx, f.papers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, q := range qs {
		want := "active" // the three misses join the bank
		if i == 0 || i == 3 {
			want = "held"
		}
		if q.Status != want {
			t.Fatalf("question %d is %s, want %s", i+1, q.Status, want)
		}
		if q.B != f.qs[i].B || q.N != f.qs[i].N {
			t.Fatalf("question %d's rating moved: b %v → %v, n %d → %d", i+1, f.qs[i].B, q.B, f.qs[i].N, q.N)
		}
	}
	if after, _ := f.st.Rating(ctx, f.exam.TopicID); after.Theta != ratingBefore.Theta || after.N != ratingBefore.N {
		t.Fatalf("the rating moved: %+v → %+v", ratingBefore, after)
	}
	events := f.events(t, id)
	if want := []string{fmt.Sprintf("hit m%d at 2", f.m1.ID), fmt.Sprintf("clear m%d at 4", f.m2.ID)}; !slices.Equal(events, want) {
		t.Fatalf("events %v, want %v", events, want)
	}

	second, err := f.svc.Submit(ctx, id, true)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("submitting twice must return the first result:\n%+v\n%+v\n%v", first, second, err)
	}
	if got := f.events(t, id); !slices.Equal(got, events) {
		t.Fatalf("the second submit recorded events: %v", got)
	}
	if h, _ := f.st.ChatHistory(ctx, 10); len(h) != 1 {
		t.Fatalf("the second submit queued another debrief: %+v", h)
	}
}

func TestSubmitMistakeEvents(t *testing.T) {
	f := sitUp(t, 1)
	answer := func(id int64) {
		f.save(t, id, 2, 1) // wrong: the option m1 tags
		f.save(t, id, 4, 0) // right, on the question m2 tags
	}
	hit, clear := fmt.Sprintf("hit m%d at 2", f.m1.ID), fmt.Sprintf("clear m%d at 4", f.m2.ID)

	first := f.start(t, 1)
	answer(first)
	submitted := t0.Add(time.Hour)
	f.clock.t = submitted
	if _, err := f.svc.Submit(ctx, first, false); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t, first); !slices.Equal(got, []string{hit, clear}) {
		t.Fatalf("events %v, want %v", got, []string{hit, clear})
	}
	if m, _ := f.st.Mistake(ctx, f.m1.ID); m.Hits != 1 || m.Status != "active" || m.Stage != 0 || m.DueAt == nil || !m.DueAt.Equal(submitted) {
		t.Fatalf("m1 after the hit: %+v", m)
	}
	if m, _ := f.st.Mistake(ctx, f.m2.ID); m.Stage != 1 || m.DueAt == nil || !m.DueAt.Equal(submitted.Add(24*time.Hour)) {
		t.Fatalf("m2 after the clear: %+v", m)
	}

	// Two days on m2 is due again, but a resit records hits and no clears.
	f.clock.t = t0.Add(48 * time.Hour)
	resit := f.start(t, 1)
	v := f.view(t, resit)
	if m, _ := f.st.Mistake(ctx, f.m2.ID); !v.Resit || !mistakes.IsDue(m.State(), v.StartedAt) {
		t.Fatalf("resit %v, m2 %+v: m2 should be due when the resit starts", v.Resit, m)
	}
	answer(resit)
	f.clock.t = t0.Add(49 * time.Hour)
	if _, err := f.svc.Submit(ctx, resit, false); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t, resit); !slices.Equal(got, []string{hit}) {
		t.Fatalf("resit events %v, want only %v", got, []string{hit})
	}
	if m, _ := f.st.Mistake(ctx, f.m1.ID); m.Hits != 2 {
		t.Fatalf("m1 after the resit: %+v", m)
	}
	if m, _ := f.st.Mistake(ctx, f.m2.ID); m.Stage != 1 {
		t.Fatalf("a resit moved m2 on: %+v", m)
	}
}

func TestAutoSubmitQueuesNoDebrief(t *testing.T) {
	f := sitUp(t, 1)
	id := f.start(t, 1)
	f.save(t, id, 1, 0)
	f.clock.t = t0.Add(10 * time.Minute) // the browser's clock ran out, early
	v, err := f.svc.Submit(ctx, id, true)
	if err != nil || !v.Submitted || !v.TimedOut || v.Results == nil {
		t.Fatalf("%+v %v", v, err)
	}
	if d := v.Results.Debrief; d.Status != "none" || d.JobID != nil || d.Text != "" || d.Error != "" {
		t.Fatalf("debrief %+v", d)
	}
	if j, err := f.st.LatestDebriefJob(ctx, id); err != nil || j != nil {
		t.Fatalf("a timeout queued a debrief: %+v, %v", j, err)
	}
	if h, _ := f.st.ChatHistory(ctx, 10); len(h) != 0 {
		t.Fatalf("chat %+v", h)
	}

	pressed := f.start(t, 1)
	f.clock.t = t0.Add(20 * time.Minute)
	v, err = f.svc.Submit(ctx, pressed, false)
	if err != nil || v.TimedOut {
		t.Fatalf("%+v %v", v, err)
	}
	j, err := f.st.LatestDebriefJob(ctx, pressed)
	if err != nil || j == nil || j.Status != "queued" || j.Request.Kind != store.JobDebrief || j.Request.SittingID != pressed {
		t.Fatalf("debrief job %+v, %v", j, err)
	}
	if d := v.Results.Debrief; d.Status != "queued" || d.JobID == nil || *d.JobID != j.ID || d.Error != "" {
		t.Fatalf("debrief %+v", d)
	}
	h, _ := f.st.ChatHistory(ctx, 10)
	if len(h) != 1 || h[0].Role != "user" || h[0].Kind != "request" || h[0].Text != "You asked Claude to debrief EX-100 paper 1." ||
		h[0].JobID == nil || *h[0].JobID != j.ID {
		t.Fatalf("chat %+v", h)
	}

	// A press within the save grace still counts as a press; one after it is
	// a timeout.
	for _, c := range []struct {
		after    time.Duration
		timedOut bool
	}{{2 * time.Second, false}, {4 * time.Second, true}} {
		id := f.start(t, 1)
		f.clock.t = f.view(t, id).Deadline.Add(c.after)
		v, err := f.svc.Submit(ctx, id, false)
		if err != nil || v.TimedOut != c.timedOut {
			t.Fatalf("pressed %v after the deadline: timed out %v, %v", c.after, v.TimedOut, err)
		}
		if j, _ := f.st.LatestDebriefJob(ctx, id); (j == nil) != c.timedOut {
			t.Fatalf("pressed %v after the deadline: debrief job %+v", c.after, j)
		}
	}
}

func TestOverdueSittingSettles(t *testing.T) {
	f := sitUp(t, 2)
	id := f.start(t, 1)
	f.save(t, id, 1, 0)
	deadline := t0.Add(130 * time.Minute)
	f.clock.t = deadline.Add(24 * time.Hour) // the learner closed the tab and came back the next day
	v := f.view(t, id)
	if !v.Submitted || !v.TimedOut || v.Results == nil || v.Results.Right != 1 || v.Results.Counted != 5 {
		t.Fatalf("an overdue sitting, read: %+v", v)
	}
	if v.Results.UsedSeconds != 130*60 {
		t.Fatalf("used %d s, want the whole 130 minutes", v.Results.UsedSeconds)
	}
	if d := v.Results.Debrief; d.Status != "none" || d.JobID != nil {
		t.Fatalf("debrief %+v", d)
	}
	if j, err := f.st.LatestDebriefJob(ctx, id); err != nil || j != nil {
		t.Fatalf("a timeout queued a debrief: %+v, %v", j, err)
	}

	// Starting settles too, so an abandoned sitting never blocks the next.
	second := f.start(t, 1)
	if v := f.view(t, second); !v.Resit || v.Submitted {
		t.Fatalf("the next sitting: %+v", v)
	}
	f.clock.t = f.clock.t.Add(3 * time.Hour)
	third, err := f.svc.StartSitting(ctx, f.papers[1].ID)
	if err != nil {
		t.Fatalf("starting with an overdue sitting open: %v", err)
	}
	if s, _ := f.st.Sitting(ctx, second); s.SubmittedAt == nil || !s.TimedOut {
		t.Fatalf("starting didn't settle the overdue sitting: %+v", s)
	}
	// And so does reading the exam.
	f.clock.t = f.clock.t.Add(3 * time.Hour)
	ev, err := f.svc.Exam(ctx, f.exam.ID)
	if err != nil || ev.Open != nil {
		t.Fatalf("exam's open sitting %+v, %v", ev.Open, err)
	}
	if s, _ := f.st.Sitting(ctx, third.SittingID); s.SubmittedAt == nil || !s.TimedOut {
		t.Fatalf("reading the exam didn't settle the overdue sitting: %+v", s)
	}
	if h, _ := f.st.ChatHistory(ctx, 10); len(h) != 0 {
		t.Fatalf("timeouts queued debriefs: %+v", h)
	}
}

// The results show the debrief job's state, the debrief's text, and its
// disputes next to their questions.
func TestResultsShowDebriefAndDisputes(t *testing.T) {
	f := sitUp(t, 1)
	id := f.start(t, 1)
	if _, err := f.svc.Submit(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	job, err := f.st.LatestDebriefJob(ctx, id)
	if err != nil || job == nil {
		t.Fatalf("%+v %v", job, err)
	}
	disputes := []store.Dispute{{Position: 4, QuestionID: f.qs[3].ID, Reason: "Option C also meets the requirements."}}
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `UPDATE sittings SET debrief = $2, disputes = $3 WHERE id = $1`, id, "Read the qualifiers first.", disputes); err != nil {
		t.Fatal(err)
	}
	if j, _ := f.st.ClaimJob(ctx); j == nil || j.ID != job.ID {
		t.Fatalf("claimed %+v", j)
	}
	if err := f.st.FinishJob(ctx, job.ID, store.JobResult{}, "Your debrief is ready."); err != nil {
		t.Fatal(err)
	}
	if s, _ := f.st.Sitting(ctx, id); !reflect.DeepEqual(s.Disputes, disputes) {
		t.Fatalf("stored disputes %+v", s.Disputes)
	}
	v := f.view(t, id)
	if d := v.Results.Debrief; d.Status != "done" || d.Text != "Read the qualifiers first." || d.JobID == nil || *d.JobID != job.ID || d.Error != "" {
		t.Fatalf("debrief %+v", d)
	}
	for i, q := range v.Questions {
		want := ""
		if i == 3 {
			want = "Option C also meets the requirements."
		}
		if q.Dispute != want {
			t.Fatalf("question %d's dispute %q, want %q", i+1, q.Dispute, want)
		}
	}

	resit := f.start(t, 1)
	if _, err := f.svc.Submit(ctx, resit, false); err != nil {
		t.Fatal(err)
	}
	job, _ = f.st.LatestDebriefJob(ctx, resit)
	if j, _ := f.st.ClaimJob(ctx); j == nil || j.ID != job.ID {
		t.Fatalf("claimed %+v", j)
	}
	if err := f.st.FailJob(ctx, job.ID, "Claude stopped before finishing."); err != nil {
		t.Fatal(err)
	}
	if d := f.view(t, resit).Results.Debrief; d.Status != "failed" || d.Error != "Claude stopped before finishing." || d.JobID == nil || *d.JobID != job.ID {
		t.Fatalf("failed debrief %+v", d)
	}
}

func TestExamViewGuide(t *testing.T) {
	f := sitUp(t, 0)
	if v, err := f.svc.Exam(ctx, f.exam.ID); err != nil || v.Guide != nil {
		t.Fatalf("an exam written in the chat: %v %+v", err, v.Guide)
	}
	st, _ := storetest.Open(t)
	e := format.NewExam{Topic: "docker", Code: "EX-200", Name: "Looked-up Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		Choose: 1, DifficultyMin: 4, DifficultyMax: 8,
		Sections: []format.NewExamSection{{Name: "Section A", Questions: 5, Covers: "Images"}}}
	src := format.Source{Title: "Example Associate (EX-200)", URL: "https://docs.example.com/ex-200.html", Version: "1.1", Date: "29 October 2026"}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e, Source: &src}, t0); err != nil {
		t.Fatal(err)
	}
	docker, err := st.TopicBySlug(ctx, "docker")
	if err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, docker.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	svc := &exam.Service{St: st, Now: f.clock.now, Rand: rand.New(rand.NewPCG(7, 7))}
	v, err := svc.Exam(ctx, exams[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	g := v.Guide
	if g == nil || g.Title != src.Title || g.URL != src.URL || g.Version != "1.1" || g.Date != "29 October 2026" || !g.ReadAt.Equal(t0) || g.Changed {
		t.Fatalf("guide %+v", g)
	}
}

func TestExamViewShowsPapersAndOpenSitting(t *testing.T) {
	f := sitUp(t, 0)
	v, err := f.svc.Exam(ctx, f.exam.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := exam.ExamView{ID: f.exam.ID, Code: "EX-100", Name: "Example Certification", Topic: "docker", TopicName: "Docker",
		Minutes: 130, PassMark: 720, PassScale: 1000, GuidePercent: 72, Choose: 1, Length: 5, NextPaper: 1, Notes: "Scenario questions.",
		Sections: []exam.SectionView{{Name: "Section A", Questions: 3, Covers: "Images"}, {Name: "Section B", Questions: 2, Covers: "Compose"}},
		Papers:   []exam.PaperView{}}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("an exam with no papers:\n%+v\nwant\n%+v", v, want)
	}
	if _, err := f.svc.WritePaper(ctx, f.exam.ID); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.svc.Exam(ctx, f.exam.ID); !v.Writing || v.Locked {
		t.Fatalf("while Claude writes paper 1: %+v", v)
	}
	f.addPaper(t)
	f.addPaper(t)
	v, _ = f.svc.Exam(ctx, f.exam.ID)
	if !v.Locked || v.NextPaper != 3 || len(v.Papers) != 2 || v.Open != nil {
		t.Fatalf("with two papers: %+v", v)
	}
	for i, p := range v.Papers {
		if p.ID != f.papers[i].ID || p.Number != i+1 || p.Questions != 5 || p.Voided != 0 || p.Sittings == nil || len(p.Sittings) != 0 {
			t.Fatalf("paper %d: %+v", i+1, p)
		}
	}

	id := f.start(t, 1)
	v, _ = f.svc.Exam(ctx, f.exam.ID)
	if o := v.Open; o == nil || o.ID != id || o.Exam != "EX-100" || o.Paper != 1 || !o.Deadline.Equal(t0.Add(130*time.Minute)) {
		t.Fatalf("open sitting %+v", o)
	}
	if s := v.Papers[0].Sittings; len(s) != 1 || s[0].ID != id || s[0].Submitted || s[0].Resit || s[0].Counted != 0 || !s[0].StartedAt.Equal(t0) {
		t.Fatalf("the open sitting's row %+v", s)
	}
	f.save(t, id, 1, 0)
	f.save(t, id, 4, 0)
	f.clock.t = t0.Add(time.Hour)
	if _, err := f.svc.Submit(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	v, _ = f.svc.Exam(ctx, f.exam.ID)
	if s := v.Papers[0].Sittings; v.Open != nil || len(s) != 1 || !s[0].Submitted || s[0].TimedOut || s[0].Right != 2 || s[0].Counted != 5 || s[0].Percent != 40 {
		t.Fatalf("after submitting: open %+v, sittings %+v", v.Open, s)
	}

	// Scores come from the answers and the questions' status, so a voided
	// question leaves every count, and new sittings leave it out.
	if err := f.st.FlagQuestion(ctx, f.qs[0].ID); err != nil {
		t.Fatal(err)
	}
	v, _ = f.svc.Exam(ctx, f.exam.ID)
	if p := v.Papers[0]; p.Voided != 1 || p.Questions != 5 || p.Sittings[0].Right != 1 || p.Sittings[0].Counted != 4 || p.Sittings[0].Percent != 25 {
		t.Fatalf("after voiding question 1: %+v", p)
	}
	r := f.view(t, id)
	if res := r.Results; res.Voided != 1 || res.Counted != 4 || res.Sections[0] != (exam.SectionScore{Name: "Section A", Right: 0, Counted: 2}) || !r.Questions[0].Voided {
		t.Fatalf("the sitting after voiding question 1: %+v", r)
	}
	next := f.view(t, f.start(t, 1))
	if len(next.Questions) != 4 || next.Questions[0].Position != 1 || next.Questions[0].QuestionID != f.qs[1].ID {
		t.Fatalf("a new sitting after voiding question 1: %+v", next.Questions)
	}
}

// "Get Claude's debrief" and Retry ask for a submitted sitting's debrief: a
// new job when none is pending or done, otherwise the one there is.
func TestRequestDebriefForTimedOut(t *testing.T) {
	f := sitUp(t, 1)
	id := f.start(t, 1)
	_, err := f.svc.RequestDebrief(ctx, id)
	if !errors.Is(err, exam.ErrNotSubmitted) || err.Error() != "submit the sitting first" {
		t.Fatalf("an open sitting: %v, want ErrNotSubmitted", err)
	}
	if h, _ := f.st.ChatHistory(ctx, 10); len(h) != 0 {
		t.Fatalf("chat %+v", h)
	}

	// Time ran out, so the submit queued no debrief.
	f.clock.t = t0.Add(10 * time.Minute)
	if v, err := f.svc.Submit(ctx, id, true); err != nil || !v.TimedOut || v.Results.Debrief.Status != "none" {
		t.Fatalf("%+v %v", v, err)
	}
	job, err := f.svc.RequestDebrief(ctx, id)
	if err != nil || job == 0 {
		t.Fatalf("job %d, %v", job, err)
	}
	if j, _ := f.st.Job(ctx, job); j.Status != "queued" || j.Request.Kind != store.JobDebrief || j.Request.SittingID != id {
		t.Fatalf("job %+v", j)
	}
	h, _ := f.st.ChatHistory(ctx, 10)
	if len(h) != 1 || h[0].Role != "user" || h[0].Kind != "request" || h[0].Text != "You asked Claude to debrief EX-100 paper 1." ||
		h[0].JobID == nil || *h[0].JobID != job {
		t.Fatalf("chat %+v", h)
	}
	if d := f.view(t, id).Results.Debrief; d.Status != "queued" || d.JobID == nil || *d.JobID != job {
		t.Fatalf("debrief %+v", d)
	}

	// A second press while it's queued or running, or once it's done, is the
	// same job.
	press := func(want int64) {
		t.Helper()
		if again, err := f.svc.RequestDebrief(ctx, id); err != nil || again != want {
			t.Fatalf("pressed again: job %d, %v; want %d", again, err, want)
		}
	}
	press(job)
	if j, _ := f.st.ClaimJob(ctx); j == nil || j.ID != job {
		t.Fatalf("claimed %+v", j)
	}
	press(job)
	if err := f.st.FailJob(ctx, job, "Claude stopped before finishing."); err != nil {
		t.Fatal(err)
	}
	retry, err := f.svc.RequestDebrief(ctx, id)
	if err != nil || retry == job {
		t.Fatalf("Retry after a failure: job %d, %v; want a new one", retry, err)
	}
	if h, _ := f.st.ChatHistory(ctx, 1); h[0].Text != "You asked Claude to debrief EX-100 paper 1." || h[0].JobID == nil || *h[0].JobID != retry {
		t.Fatalf("chat %+v", h)
	}
	if j, _ := f.st.ClaimJob(ctx); j == nil || j.ID != retry {
		t.Fatalf("claimed %+v", j)
	}
	if err := f.st.FinishJob(ctx, retry, store.JobResult{}, "Your debrief is ready."); err != nil {
		t.Fatal(err)
	}
	press(retry)
	if h, _ := f.st.ChatHistory(ctx, 10); len(h) != 4 {
		t.Fatalf("%d chat messages, want the 2 cards, the failure and the result", len(h))
	}

	// A sitting abandoned past its deadline is settled by the press, as by a
	// read, and its debrief queued.
	abandoned := f.start(t, 1)
	f.clock.t = f.view(t, abandoned).Deadline.Add(time.Hour)
	queued, err := f.svc.RequestDebrief(ctx, abandoned)
	if err != nil || queued == 0 || queued == retry {
		t.Fatalf("job %d, %v", queued, err)
	}
	if s, _ := f.st.Sitting(ctx, abandoned); s.SubmittedAt == nil || !s.TimedOut {
		t.Fatalf("the press didn't settle the overdue sitting: %+v", s)
	}
	if j, _ := f.st.LatestDebriefJob(ctx, abandoned); j == nil || j.ID != queued {
		t.Fatalf("latest debrief job %+v, want %d", j, queued)
	}
	if _, err := f.svc.RequestDebrief(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an unknown sitting: %v", err)
	}
}
