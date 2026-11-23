package store_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"quizroom/internal/format"
	"quizroom/internal/mistakes"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// paperExam sets up EX-100 in a new topic: sections of 3 and 2 questions,
// one of them Choose-N.
func paperExam(t *testing.T, st *store.Store) store.Exam {
	t.Helper()
	e := rubric(3, 2)
	e.Choose = 1
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Topic: examTopic(4), Exam: e}, now); err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, topic(t, st, "example").ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	return exams[0]
}

// paperQuestions are a whole paper of paperExam at positions 1..5: three
// questions of section A (the third a Choose-N), then two of section B.
func paperQuestions(e store.Exam, tag string) []store.PaperQuestion {
	var out []store.PaperQuestion
	for i := 0; i < 5; i++ {
		q := format.Question{Topic: "example", Subtopic: "objective-1", Kind: format.Single, Difficulty: 5,
			Stem: fmt.Sprintf("Paper %s, question %d: which option meets the requirements?", tag, i+1),
			Options: []format.Option{
				{Text: "right", Correct: true, Explanation: "e"},
				{Text: "wrong 1", Explanation: "e"}, {Text: "wrong 2", Explanation: "e"}, {Text: "wrong 3", Explanation: "e"},
			}}
		if i == 2 {
			q.Kind = format.Choose
			q.Options[1].Correct = true
			q.Options = append(q.Options, format.Option{Text: "wrong 4", Explanation: "e"})
		}
		sec := e.Sections[0]
		if i >= 3 {
			sec = e.Sections[1]
		}
		out = append(out, store.PaperQuestion{SectionID: sec.ID, Position: i + 1, Question: q})
	}
	return out
}

func stemCount(t *testing.T, st *store.Store, slug string) int {
	t.Helper()
	k, err := st.Known(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(k.StemKeys[slug])
}

func TestStorePaperNumbers(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	m, _, err := st.AddMistake(ctx, "example", "objective-1", "the cheapest option is always right", "read the requirements first", mistakes.Chat, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetNeedsQuestions(ctx, m.ID, true); err != nil {
		t.Fatal(err)
	}
	first := paperQuestions(ex, "one")
	first[0].Question.Options[1].Mistake = fmt.Sprintf("m%d", m.ID)

	n, err := st.StorePaper(ctx, ex.ID, 0, first, now)
	if err != nil || n != 1 {
		t.Fatalf("first paper: number %d, %v", n, err)
	}
	papers, err := st.ExamPapers(ctx, ex.ID)
	if err != nil || len(papers) != 1 || papers[0].Number != 1 || papers[0].ExamID != ex.ID || !papers[0].CreatedAt.Equal(now) {
		t.Fatalf("%v %+v", err, papers)
	}
	qs, err := st.PaperQuestions(ctx, papers[0].ID)
	if err != nil || len(qs) != 5 {
		t.Fatalf("%v: %d questions", err, len(qs))
	}
	for i, q := range qs {
		want := first[i]
		if q.Status != "held" || q.PaperID == nil || *q.PaperID != papers[0].ID || q.PaperPosition == nil || *q.PaperPosition != i+1 ||
			q.SectionID == nil || *q.SectionID != want.SectionID || q.Stem != want.Question.Stem || q.Kind != string(want.Question.Kind) {
			t.Fatalf("question %d: %+v", i+1, q)
		}
	}
	if q := qs[0]; q.Options[1].MistakeID != m.ID || len(q.MistakeIDs) != 1 || q.MistakeIDs[0] != m.ID {
		t.Fatalf("the tag resolves as in ApplyReply: %+v", q)
	}
	// A held question can't serve practice, so the mistake still needs questions.
	if got, _ := st.Mistake(ctx, m.ID); !got.NeedsQuestions {
		t.Fatal("storing a paper must not clear needs_questions")
	}
	if c, _ := st.CountQuestions(ctx, ex.TopicID); c != 0 {
		t.Fatalf("held questions joined the bank: %d", c)
	}

	n, err = st.StorePaper(ctx, ex.ID, 0, paperQuestions(ex, "two"), now)
	if err != nil || n != 2 {
		t.Fatalf("second paper: number %d, %v", n, err)
	}
	if c, _ := st.PaperCount(ctx, ex.ID); c != 2 {
		t.Fatalf("papers %d", c)
	}
	stems, err := st.PaperStems(ctx, ex.ID, 6)
	if err != nil || len(stems) != 6 || !strings.HasPrefix(stems[0], "Paper two,") || !strings.HasPrefix(stems[5], "Paper one,") {
		t.Fatalf("newest paper first: %v %q", err, stems)
	}
}

func TestStorePaperAllOrNothing(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	bank := storetest.AddQuestions(t, st, "example", "objective-1", 1, 5)
	qs := paperQuestions(ex, "dup")
	qs[3].Question.Stem = "  " + strings.ToUpper(bank[0].Stem) // the same stem key

	if _, err := st.StorePaper(ctx, ex.ID, 0, qs, now); !errors.Is(err, store.ErrDuplicateStem) {
		t.Fatalf("err %v, want ErrDuplicateStem", err)
	}
	if papers, err := st.ExamPapers(ctx, ex.ID); err != nil || len(papers) != 0 {
		t.Fatalf("%v %+v", err, papers)
	}
	if c, _ := st.PaperCount(ctx, ex.ID); c != 0 {
		t.Fatalf("papers %d", c)
	}
	if c := stemCount(t, st, "example"); c != 1 {
		t.Fatalf("%d questions in the topic, want only the bank's 1", c)
	}
	// Nothing was taken: the next paper is still Paper 1.
	if n, err := st.StorePaper(ctx, ex.ID, 0, paperQuestions(ex, "fixed"), now); err != nil || n != 1 {
		t.Fatalf("number %d, %v", n, err)
	}
}
