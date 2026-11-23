package exam_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"quizroom/internal/exam"
	"quizroom/internal/format"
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
