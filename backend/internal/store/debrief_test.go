package store_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/format"
	"quizroom/internal/mistakes"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// debriefed is a submitted sitting of paperExam's paper 1 that missed the
// positions given, and the debrief job queued for it.
func debriefed(t *testing.T, st *store.Store, paper store.Paper, qs []store.Question, at time.Time, missed ...int) (store.Sitting, []store.SittingAnswer, int64) {
	t.Helper()
	s, err := st.CreateSitting(ctx, paper.ID, at, at.Add(130*time.Minute), unanswered(qs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SubmitSitting(ctx, s.ID, at.Add(time.Hour), false, func(state store.SubmitState) (store.SubmitUpdate, error) {
		upd := store.SubmitUpdate{Correct: map[int64]bool{}}
		for _, a := range state.Answers {
			miss := slices.Contains(missed, a.Position)
			upd.Correct[a.ID] = !miss
			if miss {
				upd.Release = append(upd.Release, a.QuestionID)
			}
		}
		return upd, nil
	}); err != nil {
		t.Fatal(err)
	}
	if s, err = st.Sitting(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	answers, err := st.SittingAnswers(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	job, err := st.CreateChatJob(ctx, "You asked Claude to debrief EX-100 paper 1.", "request", store.JobRequest{Kind: store.JobDebrief, SittingID: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	return s, answers, job
}

// lookAlike is a single-answer question in example › objective-1, with its
// wrong options tagged in order.
func lookAlike(stem string, tags ...string) format.Question {
	q := format.Question{Topic: "example", Subtopic: "objective-1", Kind: format.Single, Difficulty: 5, Stem: stem,
		Options: []format.Option{
			{Text: "right", Correct: true, Explanation: "e"},
			{Text: "wrong 1", Explanation: "e"}, {Text: "wrong 2", Explanation: "e"}, {Text: "wrong 3", Explanation: "e"},
		}}
	for i, tag := range tags {
		q.Options[i+1].Mistake = tag
	}
	return q
}

func ids(qs []store.Question) []int64 {
	out := []int64{}
	for _, q := range qs {
		out = append(out, q.ID)
	}
	return out
}

func TestApplyDebriefStoresAll(t *testing.T) {
	st, url := storetest.Open(t)
	ex := paperExam(t, st)
	listed, _, err := st.AddMistake(ctx, "example", "objective-1", "the cheapest option is always right", "read the requirements first", mistakes.Chat, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetNeedsQuestions(ctx, listed.ID, true); err != nil {
		t.Fatal(err)
	}
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	s, answers, job := debriefed(t, st, papers[0], qs, now, 2, 4)
	submitted := *s.SubmittedAt
	before, _ := st.Mistakes(ctx, ex.TopicID)
	stems := stemCount(t, st, "example")

	// Two calls' mistakes: a new one for question 2, and for question 4 the
	// listed belief, named twice.
	ms := []store.DebriefMistake{
		{Key: "c1:n1", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: "a read replica takes writes", Correction: "only the primary takes writes"},
		{Key: "c1:n2", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: "THE CHEAPEST OPTION IS ALWAYS RIGHT", Correction: "read the requirements first"},
		{Key: "c2:n1", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: "the cheapest option is always right", Correction: "read the requirements first"},
	}
	las := []store.DebriefLookAlike{
		{MirrorsID: qs[3].ID, SubtopicID: qs[3].SubtopicID, Question: lookAlike("A look-alike of question 4?", "c1:n2")},
		{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("A look-alike of question 2?", "c1:n1", fmt.Sprintf("m%d", listed.ID))},
		{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("  " + strings.ToUpper(qs[0].Stem))}, // question 1's stem
	}
	disputes := []store.Dispute{{Position: 5, QuestionID: qs[4].ID, Reason: "Option B also meets the requirements."}}
	at := submitted.Add(5 * time.Minute)

	// A failure mid-way stores nothing.
	broken := append(slices.Clone(las), store.DebriefLookAlike{MirrorsID: 999999, SubtopicID: qs[1].SubtopicID, Question: lookAlike("Mirrors no question?")})
	if _, _, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.", ms, broken, disputes, at); err == nil {
		t.Fatal("a look-alike of a question that doesn't exist was stored")
	}
	if got, _ := st.Mistakes(ctx, ex.TopicID); len(got) != len(before) {
		t.Fatalf("%d mistakes after a failed debrief, want %d", len(got), len(before))
	}
	if m, _ := st.Mistake(ctx, listed.ID); m.Hits != 0 || !m.NeedsQuestions {
		t.Fatalf("a failed debrief changed the listed mistake: %+v", m)
	}
	if got := stemCount(t, st, "example"); got != stems {
		t.Fatalf("%d questions after a failed debrief, want %d", got, stems)
	}
	if got, err := st.SittingLookAlikes(ctx, s.ID); err != nil || len(got) != 0 {
		t.Fatalf("look-alikes after a failed debrief: %+v, %v", got, err)
	}
	if got, _ := st.Sitting(ctx, s.ID); got.Debrief != "" || len(got.Disputes) != 0 {
		t.Fatalf("a failed debrief was stored on the sitting: %+v", got)
	}

	added, dropped, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.", ms, las, disputes, at)
	if err != nil {
		t.Fatal(err)
	}
	if len(dropped) != 1 || dropped[0].Reason != format.ReasonDuplicate || !strings.HasPrefix(dropped[0].What, "question: ") {
		t.Fatalf("dropped %+v, want question 1's stem as a duplicate", dropped)
	}
	if len(added) != 2 {
		t.Fatalf("added %d look-alikes", len(added))
	}
	for i, want := range []int64{qs[3].ID, qs[1].ID} {
		q := added[i]
		if q.Status != "active" || q.MirrorsID == nil || *q.MirrorsID != want || q.TopicID != ex.TopicID || q.SubtopicID != qs[1].SubtopicID ||
			q.PaperID != nil || q.SectionID != nil || q.PaperPosition != nil || !q.CreatedAt.Equal(at) {
			t.Fatalf("look-alike %d: %+v", i+1, q)
		}
	}
	if got := stemCount(t, st, "example"); got != stems+2 {
		t.Fatalf("%d questions, want %d", got, stems+2)
	}
	if got, err := st.SittingLookAlikes(ctx, s.ID); err != nil || !slices.Equal(ids(got), []int64{added[1].ID, added[0].ID}) {
		t.Fatalf("the sitting's look-alikes %v, %v; want question 2's, then 4's", ids(got), err)
	}

	after, _ := st.Mistakes(ctx, ex.TopicID)
	if len(after) != len(before)+1 {
		t.Fatalf("%d mistakes, want %d: the listed belief is reused", len(after), len(before)+1)
	}
	var fresh store.Mistake
	for _, m := range after {
		if m.Belief == "a read replica takes writes" {
			fresh = m
		}
	}
	if fresh.Source != "exam" || fresh.Status != "active" || fresh.Stage != 0 || fresh.Hits != 1 || fresh.DueAt == nil || !fresh.DueAt.Equal(submitted) ||
		fresh.SubtopicID != qs[1].SubtopicID || fresh.Correction != "only the primary takes writes" || !fresh.CreatedAt.Equal(at) {
		t.Fatalf("the new mistake: %+v", fresh)
	}
	m, _ := st.Mistake(ctx, listed.ID)
	if m.Hits != 1 || m.Status != "active" || m.DueAt == nil || !m.DueAt.Equal(submitted) || m.Source != "chat" {
		t.Fatalf("the listed mistake gets one hit for its miss: %+v", m)
	}
	if m.NeedsQuestions {
		t.Fatal("a look-alike tagged with the mistake can serve it, so it no longer needs questions")
	}

	if q := added[0]; q.Options[1].MistakeID != listed.ID || !slices.Equal(q.MistakeIDs, []int64{listed.ID}) {
		t.Fatalf("question 4's look-alike tags: %+v", q)
	}
	if q := added[1]; q.Options[1].MistakeID != fresh.ID || q.Options[2].MistakeID != listed.ID || q.Options[0].MistakeID != 0 ||
		!slices.Equal(q.MistakeIDs, []int64{fresh.ID, listed.ID}) {
		t.Fatalf("question 2's look-alike tags: %+v", q)
	}

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	events := func(mistakeID int64) []string {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT kind, answer_id, sitting_answer_id, happened_at FROM mistake_events WHERE mistake_id = $1 ORDER BY id`, mistakeID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var kind string
			var answerID, sittingAnswerID *int64
			var happened time.Time
			if err := rows.Scan(&kind, &answerID, &sittingAnswerID, &happened); err != nil {
				t.Fatal(err)
			}
			if answerID != nil || sittingAnswerID == nil || !happened.Equal(submitted) {
				t.Fatalf("m%d's %s: answer %v, sitting answer %v, at %v (submitted %v)", mistakeID, kind, answerID, sittingAnswerID, happened, submitted)
			}
			out = append(out, fmt.Sprintf("%s %d", kind, *sittingAnswerID))
		}
		return out
	}
	if got, want := events(fresh.ID), []string{fmt.Sprintf("hit %d", answers[1].ID)}; !slices.Equal(got, want) {
		t.Fatalf("the new mistake's events %v, want %v", got, want)
	}
	if got, want := events(listed.ID), []string{fmt.Sprintf("hit %d", answers[3].ID)}; !slices.Equal(got, want) {
		t.Fatalf("the listed mistake's events %v, want %v", got, want)
	}

	got, err := st.Sitting(ctx, s.ID)
	if err != nil || got.Debrief != "Read the qualifiers first." || !reflect.DeepEqual(got.Disputes, disputes) {
		t.Fatalf("the sitting %+v, %v", got, err)
	}
}

func TestSittingLookAlikes(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	first, _, firstJob := debriefed(t, st, papers[0], qs, now, 1, 2, 3, 4, 5)
	resit, _, resitJob := debriefed(t, st, papers[0], qs, now.Add(3*time.Hour), 1, 2, 3, 4, 5)
	like := func(of store.Question, stem string) store.DebriefLookAlike {
		return store.DebriefLookAlike{MirrorsID: of.ID, SubtopicID: of.SubtopicID, Question: lookAlike(stem)}
	}
	apply := func(sittingID, jobID int64, las ...store.DebriefLookAlike) []store.Question {
		t.Helper()
		added, dropped, err := st.ApplyDebrief(ctx, sittingID, jobID, "Debrief.", nil, las, nil, now.Add(5*time.Hour))
		if err != nil || len(dropped) != 0 || len(added) != len(las) {
			t.Fatalf("added %d, dropped %+v, %v", len(added), dropped, err)
		}
		return added
	}

	chatJob, err := st.CreateChatJob(ctx, "hello", "message", store.JobRequest{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	apply(first.ID, chatJob, like(qs[1], "Mirrors question 2, from a chat job?"))
	mine := apply(first.ID, firstJob, like(qs[3], "Mirrors question 4?"), like(qs[0], "Mirrors question 1?"), like(qs[2], "Mirrors question 3?"))
	theirs := apply(resit.ID, resitJob, like(qs[1], "The resit's, mirroring question 2?"))
	if _, _, err := st.ApplyReply(ctx, firstJob, format.Clean{Questions: []format.Question{lookAlike("Mirrors nothing?")}}, now); err != nil {
		t.Fatal(err)
	}

	if got, err := st.SittingLookAlikes(ctx, first.ID); err != nil || !slices.Equal(ids(got), []int64{mine[1].ID, mine[2].ID, mine[0].ID}) {
		t.Fatalf("the first sitting's look-alikes %v, %v; want questions 1, 3 and 4's %v", ids(got), err, ids(mine))
	}
	if got, err := st.SittingLookAlikes(ctx, resit.ID); err != nil || !slices.Equal(ids(got), ids(theirs)) {
		t.Fatalf("the resit's look-alikes %v, %v; want %v", ids(got), err, ids(theirs))
	}
	if err := st.FlagQuestion(ctx, mine[2].ID); err != nil {
		t.Fatal(err)
	}
	if got, err := st.SittingLookAlikes(ctx, first.ID); err != nil || !slices.Equal(ids(got), []int64{mine[1].ID, mine[0].ID}) {
		t.Fatalf("after flagging question 3's look-alike: %v, %v", ids(got), err)
	}
	if got, err := st.SittingLookAlikes(ctx, 999999); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("an unknown sitting: %v, %v", got, err)
	}
}
