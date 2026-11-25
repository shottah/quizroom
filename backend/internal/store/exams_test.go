package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/format"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

func examTopic(subtopics int) *format.NewTopic {
	t := &format.NewTopic{Slug: "example", Name: "Example", Description: "An example topic", ConfusionGroups: []string{}}
	for i := 0; i < subtopics; i++ {
		t.Subtopics = append(t.Subtopics, format.NewSubtopic{Slug: fmt.Sprintf("objective-%d", i+1), Name: fmt.Sprintf("Objective %d", i+1)})
	}
	return t
}

func rubric(counts ...int) *format.NewExam {
	e := &format.NewExam{Topic: "example", Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		Choose: 10, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario questions."}
	for i, n := range counts {
		e.Sections = append(e.Sections, format.NewExamSection{Name: fmt.Sprintf("Section %c", 'A'+i), Questions: n, Covers: fmt.Sprintf("Covers %d", i)})
	}
	return e
}

func TestApplyReplyCreatesTopicWithExam(t *testing.T) {
	st := storetest.New(t)
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(14), Exam: rubric(19, 17, 16, 13)}, now); err != nil {
		t.Fatal(err)
	}
	tp := topic(t, st, "example")
	exams, err := st.TopicExams(ctx, tp.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	e := exams[0]
	if e.Code != "EX-100" || e.TopicID != tp.ID || e.Minutes != 130 || e.PassMark != 720 || e.PassScale != 1000 || e.Choose != 10 ||
		e.DifficultyMin != 4 || e.DifficultyMax != 8 || e.Notes != "Scenario questions." || e.CreatedAt.IsZero() || len(e.Sections) != 4 {
		t.Fatalf("%+v", e)
	}
	for i, want := range []int{19, 17, 16, 13} {
		if s := e.Sections[i]; s.Position != i || s.Questions != want || s.Name != fmt.Sprintf("Section %c", 'A'+i) {
			t.Fatalf("section %d: %+v", i, s)
		}
	}
	got, err := st.Exam(ctx, e.ID)
	if err != nil || got.Code != "EX-100" || len(got.Sections) != 4 {
		t.Fatalf("%v %+v", err, got)
	}
	if n, err := st.PaperCount(ctx, e.ID); err != nil || n != 0 {
		t.Fatalf("papers %d %v", n, err)
	}
	if subs, _ := st.Subtopics(ctx, tp.ID); len(subs) != 14 {
		t.Fatalf("%d subtopics", len(subs))
	}
	k, err := st.Known(ctx)
	if err != nil || k.Exams["example"]["ex-100"] != (format.KnownExam{ID: e.ID, Code: "EX-100", Papers: 0}) {
		t.Fatalf("%v %+v", err, k.Exams)
	}
}

func TestApplyReplyReplacesRubricKeepsSubtopics(t *testing.T) {
	st := storetest.New(t)
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(14), Exam: rubric(19, 17, 16, 13)}, now); err != nil {
		t.Fatal(err)
	}
	tp := topic(t, st, "example")
	before, _ := st.TopicExams(ctx, tp.ID)
	subsBefore, _ := st.Subtopics(ctx, tp.ID)

	fix := rubric(30, 20, 15)
	fix.Code, fix.Minutes = "ex-100", 150
	_, dropped, err := st.ApplyReply(ctx, 0, format.Clean{Exam: fix, ReplaceExam: before[0].ID}, now)
	if err != nil || len(dropped) != 0 {
		t.Fatalf("%v %+v", err, dropped)
	}
	after, _ := st.TopicExams(ctx, tp.ID)
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].Minutes != 150 || after[0].Code != "ex-100" || len(after[0].Sections) != 3 || after[0].Sections[0].Questions != 30 {
		t.Fatalf("%+v", after)
	}
	subsAfter, _ := st.Subtopics(ctx, tp.ID)
	if len(subsAfter) != len(subsBefore) {
		t.Fatalf("subtopics %d, want %d", len(subsAfter), len(subsBefore))
	}
	for i := range subsAfter {
		if subsAfter[i] != subsBefore[i] {
			t.Fatalf("subtopic %d changed: %+v → %+v", i, subsBefore[i], subsAfter[i])
		}
	}
}

func TestApplyReplyLockedInsideTransaction(t *testing.T) {
	st, url := storetest.Open(t)
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(6), Exam: rubric(19, 17, 16, 13)}, now); err != nil {
		t.Fatal(err)
	}
	tp := topic(t, st, "example")
	before, _ := st.TopicExams(ctx, tp.ID)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `INSERT INTO papers (exam_id, number) VALUES ($1, 1)`, before[0].ID); err != nil {
		t.Fatal(err)
	}

	// The reply was checked while the exam had no papers; the paper arrived after.
	fix := rubric(30, 20, 15)
	_, dropped, err := st.ApplyReply(ctx, 0, format.Clean{Exam: fix, ReplaceExam: before[0].ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(dropped) != 1 || dropped[0].What != "exam: EX-100" || dropped[0].Reason != "EX-100 has papers, so its rubric is locked" {
		t.Fatalf("%+v", dropped)
	}
	after, _ := st.TopicExams(ctx, tp.ID)
	if len(after) != 1 || len(after[0].Sections) != 4 || after[0].Sections[0].Questions != 19 || after[0].Minutes != 130 {
		t.Fatalf("rubric changed: %+v", after)
	}
	if n, _ := st.PaperCount(ctx, before[0].ID); n != 1 {
		t.Fatalf("papers %d", n)
	}
}

var guideSrc = format.Source{Title: "Example Associate (EX-100)", URL: "https://docs.example.com/ex-100/ex-100.html", Version: "1.1", Date: "October 29, 2026"}

var t0 = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

func onlyExam(t *testing.T, st *store.Store) store.Exam {
	t.Helper()
	exams, err := st.TopicExams(ctx, topic(t, st, "example").ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	return exams[0]
}

func checkGuide(t *testing.T, got *store.ExamGuide, src format.Source, readAt time.Time, changed bool) {
	t.Helper()
	if got == nil || got.Title != src.Title || got.URL != src.URL || got.Version != src.Version || got.Date != src.Date ||
		!got.ReadAt.Equal(readAt) || got.Changed != changed {
		t.Fatalf("guide %+v, want %+v read %v changed %v", got, src, readAt, changed)
	}
}

func TestApplyReplyStoresGuide(t *testing.T) {
	st := storetest.New(t)
	src := guideSrc
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(6), Exam: rubric(19, 17), Source: &src}, t0); err != nil {
		t.Fatal(err)
	}
	e := onlyExam(t, st)
	got, err := st.Exam(ctx, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkGuide(t, got.Guide, guideSrc, t0, false)
	checkGuide(t, e.Guide, guideSrc, t0, false)
}

func TestChatExamHasNoGuide(t *testing.T) {
	st := storetest.New(t)
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(6), Exam: rubric(19, 17)}, t0); err != nil {
		t.Fatal(err)
	}
	e := onlyExam(t, st)
	if e.Guide != nil {
		t.Fatalf("%+v", e.Guide)
	}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: rubric(20, 20), ReplaceExam: e.ID}, t0); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Exam(ctx, e.ID); err != nil || got.Guide != nil {
		t.Fatalf("%v %+v", err, got.Guide)
	}
}

func TestChatCorrectionMarksGuideChanged(t *testing.T) {
	st := storetest.New(t)
	src := guideSrc
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(6), Exam: rubric(19, 17), Source: &src}, t0); err != nil {
		t.Fatal(err)
	}
	id := onlyExam(t, st).ID
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: rubric(20, 20), ReplaceExam: id}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := st.Exam(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	checkGuide(t, got.Guide, guideSrc, t0, true)
}

func TestLookupReplacementClearsMark(t *testing.T) {
	st := storetest.New(t)
	src := guideSrc
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(6), Exam: rubric(19, 17), Source: &src}, t0); err != nil {
		t.Fatal(err)
	}
	id := onlyExam(t, st).ID
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: rubric(20, 20), ReplaceExam: id}, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	next := format.Source{Title: "Example Associate (EX-100), 2nd edition", URL: "https://docs.example.com/ex-100/v2.html", Version: "2.0", Date: "December 1, 2026"}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: rubric(18, 18), ReplaceExam: id, Source: &next}, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := st.Exam(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	checkGuide(t, got.Guide, next, t0.Add(2*time.Hour), false)
}

func TestExamFromBeforeGuides(t *testing.T) {
	st, url := storetest.Open(t)
	tp := topic(t, st, "docker")
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var id int64
	if err := conn.QueryRow(ctx, `INSERT INTO exams (topic_id, code, name, minutes, pass_mark, pass_scale, difficulty_min, difficulty_max)
		VALUES ($1, 'OLD-1', 'Old exam', 60, 700, 1000, 3, 7) RETURNING id`, tp.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	got, err := st.Exam(ctx, id)
	if err != nil || got.Guide != nil {
		t.Fatalf("%v %+v", err, got.Guide)
	}
}
