package store_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/format"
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
