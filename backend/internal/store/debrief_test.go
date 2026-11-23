package store_test

import (
	"context"
	"errors"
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
	apply := func(sittingID, jobID int64, text string, las ...store.DebriefLookAlike) []store.Question {
		t.Helper()
		added, dropped, err := st.ApplyDebrief(ctx, sittingID, jobID, text, nil, las, nil, now.Add(5*time.Hour))
		if err != nil || len(dropped) != 0 || len(added) != len(las) {
			t.Fatalf("added %d, dropped %+v, %v", len(added), dropped, err)
		}
		return added
	}

	chatJob, err := st.CreateChatJob(ctx, "hello", "message", store.JobRequest{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	// With no debrief text, so the sitting's own debrief can still follow.
	apply(first.ID, chatJob, "", like(qs[1], "Mirrors question 2, from a chat job?"))
	mine := apply(first.ID, firstJob, "Debrief.", like(qs[3], "Mirrors question 4?"), like(qs[0], "Mirrors question 1?"), like(qs[2], "Mirrors question 3?"))
	theirs := apply(resit.ID, resitJob, "Debrief.", like(qs[1], "The resit's, mirroring question 2?"))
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

// A miss flagged as wrong while Claude was writing gets neither its
// look-alike nor its mistake, and so no hit; the other misses keep theirs,
// and disputes stay.
func TestApplyDebriefSkipsFlaggedMisses(t *testing.T) {
	st, url := storetest.Open(t)
	ex := paperExam(t, st)
	listed, _, err := st.AddMistake(ctx, "example", "objective-1", "the cheapest option is always right", "read the requirements first", mistakes.Chat, now)
	if err != nil {
		t.Fatal(err)
	}
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	s, answers, job := debriefed(t, st, papers[0], qs, now, 2, 4)
	if err := st.FlagQuestion(ctx, qs[1].ID); err != nil {
		t.Fatal(err)
	}
	before, _ := st.Mistakes(ctx, ex.TopicID)

	ms := []store.DebriefMistake{
		{Key: "c1:n1", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: "a read replica takes writes", Correction: "only the primary takes writes"},
		{Key: "c1:n2", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: listed.Belief, Correction: listed.Correction},
		{Key: "c1:n3", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: "a bigger instance is always faster", Correction: "measure it first"},
	}
	las := []store.DebriefLookAlike{
		{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("A look-alike of the flagged question?", "c1:n1")},
		{MirrorsID: qs[3].ID, SubtopicID: qs[3].SubtopicID, Question: lookAlike("A look-alike of question 4?", "c1:n3", "c1:n1")},
	}
	disputes := []store.Dispute{{Position: 2, QuestionID: qs[1].ID, Reason: "Option B also meets the requirements."}}
	added, dropped, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.", ms, las, disputes, now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := []format.Dropped{
		{What: "mistake: a read replica takes writes", Reason: format.ReasonVoided},
		{What: "mistake: the cheapest option is always right", Reason: format.ReasonVoided},
		{What: "question: A look-alike of the flagged question?", Reason: format.ReasonVoided},
	}
	if !reflect.DeepEqual(dropped, want) {
		t.Fatalf("dropped %+v, want %+v", dropped, want)
	}

	after, _ := st.Mistakes(ctx, ex.TopicID)
	if len(after) != len(before)+1 {
		t.Fatalf("%d mistakes, want %d: only question 4's is new", len(after), len(before)+1)
	}
	var fourth store.Mistake
	for _, m := range after {
		if m.Belief == "a read replica takes writes" {
			t.Fatalf("the flagged miss's mistake was stored: %+v", m)
		}
		if m.Belief == "a bigger instance is always faster" {
			fourth = m
		}
	}
	if fourth.Source != "exam" || fourth.Status != "active" || fourth.Hits != 1 {
		t.Fatalf("question 4's mistake %+v", fourth)
	}
	if m, _ := st.Mistake(ctx, listed.ID); m.Hits != 0 {
		t.Fatalf("the flagged miss's reused belief got a hit: %+v", m)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var hits int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM mistake_events WHERE sitting_answer_id = $1`, answers[1].ID).Scan(&hits); err != nil || hits != 0 {
		t.Fatalf("%d events on the flagged miss's answer, %v", hits, err)
	}

	if len(added) != 1 || added[0].MirrorsID == nil || *added[0].MirrorsID != qs[3].ID {
		t.Fatalf("added %+v, want question 4's look-alike only", added)
	}
	if q := added[0]; q.Options[1].MistakeID != fourth.ID || q.Options[2].MistakeID != 0 || !slices.Equal(q.MistakeIDs, []int64{fourth.ID}) {
		t.Fatalf("question 4's look-alike keeps no tag of the skipped mistake: %+v", q)
	}
	if got, _ := st.SittingLookAlikes(ctx, s.ID); !slices.Equal(ids(got), ids(added)) {
		t.Fatalf("the sitting's look-alikes %v, want %v", ids(got), ids(added))
	}
	if got, _ := st.Sitting(ctx, s.ID); got.Debrief != "Read the qualifiers first." || !reflect.DeepEqual(got.Disputes, disputes) {
		t.Fatalf("the sitting %+v: the debrief and its disputes are stored", got)
	}
}

// A flag in progress holds the debrief until it commits, and the debrief then
// sees the question flagged.
func TestApplyDebriefWaitsForAFlag(t *testing.T) {
	st, url := storetest.Open(t)
	ex := paperExam(t, st)
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	s, answers, job := debriefed(t, st, papers[0], qs, now, 2)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	flag, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = flag.Rollback(ctx) }()
	if _, err := flag.Exec(ctx, `UPDATE questions SET status = 'flagged' WHERE id = $1`, qs[1].ID); err != nil {
		t.Fatal(err)
	}

	type result struct {
		added []store.Question
		err   error
	}
	done := make(chan result, 1)
	go func() {
		added, _, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.",
			[]store.DebriefMistake{{Key: "c1:n1", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: "a read replica takes writes", Correction: "only the primary does"}},
			[]store.DebriefLookAlike{{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("A look-alike of question 2?", "c1:n1")}},
			nil, now.Add(2*time.Hour))
		done <- result{added, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("the debrief didn't wait for the flag: added %d, %v", len(r.added), r.err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := flag.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || len(r.added) != 0 {
		t.Fatalf("added %d look-alikes, %v; want none for a flagged miss", len(r.added), r.err)
	}
	if ms, _ := st.Mistakes(ctx, ex.TopicID); len(ms) != 0 {
		t.Fatalf("mistakes %+v", ms)
	}
}

// waitBlocked waits until some backend is waiting for a lock that pid holds.
// It polls on its own connection, outside any transaction, so each look is
// fresh.
func waitBlocked(t *testing.T, url string, pid uint32) {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var blocked bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)))`, int64(pid)).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("nothing waited for backend %d's locks", pid)
		}
	}
}

// A debrief locks the existing mistakes it changes in ID order, as a flag
// replays them, whatever order the reply names them in. Here a flag holds the
// older mistake and wants the newer one, while the debrief reaches the newer
// one first: neither may deadlock.
func TestApplyDebriefLocksMistakesInIDOrder(t *testing.T) {
	type debrief func(older, newer store.Mistake, answers []store.SittingAnswer, qs []store.Question) ([]store.DebriefMistake, []store.DebriefLookAlike)
	for _, c := range []struct {
		name    string
		debrief debrief // what's stored for misses 2 and 4
		hits    [2]int  // the older and the newer mistake's hits after it
	}{
		{"reused beliefs, the newer named first", func(older, newer store.Mistake, answers []store.SittingAnswer, qs []store.Question) ([]store.DebriefMistake, []store.DebriefLookAlike) {
			return []store.DebriefMistake{
				{Key: "c1:n1", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: newer.Belief, Correction: newer.Correction},
				{Key: "c1:n2", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: older.Belief, Correction: older.Correction},
			}, nil
		}, [2]int{1, 1}},
		{"a reused belief, and a look-alike tagged with the older mistake", func(older, newer store.Mistake, answers []store.SittingAnswer, qs []store.Question) ([]store.DebriefMistake, []store.DebriefLookAlike) {
			ms := []store.DebriefMistake{{Key: "c1:n1", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: newer.Belief, Correction: newer.Correction}}
			las := []store.DebriefLookAlike{{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("A look-alike of question 2?", fmt.Sprintf("m%d", older.ID))}}
			return ms, las
		}, [2]int{0, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, url := storetest.Open(t)
			ex := paperExam(t, st)
			older, _, err := st.AddMistake(ctx, "example", "objective-1", "the cheapest option is always right", "read the requirements first", mistakes.Chat, now)
			if err != nil {
				t.Fatal(err)
			}
			newer, _, err := st.AddMistake(ctx, "example", "objective-1", "a bigger instance is always faster", "measure it first", mistakes.Chat, now)
			if err != nil || newer.ID <= older.ID {
				t.Fatalf("mistakes m%d, m%d, %v", older.ID, newer.ID, err)
			}
			papers, all := sittingPapers(t, st, ex, 1)
			qs := all[0]
			s, answers, job := debriefed(t, st, papers[0], qs, now, 2, 4)
			ms, las := c.debrief(older, newer, answers, qs)

			conn, err := pgx.Connect(ctx, url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			flag, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = flag.Rollback(ctx) }()
			lock := func(id int64) error {
				wait, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				_, err := flag.Exec(wait, `SELECT id FROM mistakes WHERE id = $1 FOR UPDATE`, id)
				return err
			}
			if err := lock(older.ID); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				_, _, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.", ms, las, nil, now.Add(2*time.Hour))
				done <- err
			}()
			waitBlocked(t, url, conn.PgConn().PID())
			if err := lock(newer.ID); err != nil {
				t.Fatalf("the flag couldn't lock m%d after m%d: %v", newer.ID, older.ID, err)
			}
			if err := flag.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("the debrief: %v", err)
			}
			for i, m := range []store.Mistake{older, newer} {
				if got, _ := st.Mistake(ctx, m.ID); got.Hits != c.hits[i] {
					t.Fatalf("m%d after the debrief: %+v, want %d hits", m.ID, got, c.hits[i])
				}
			}
		})
	}
}

// A sitting has one debrief: once its text is stored, another debrief of it
// (a retry after a restart cut the first job short, or two presses at once)
// is refused and stores nothing.
func TestApplyDebriefRefusesSecond(t *testing.T) {
	st, _ := storetest.Open(t)
	ex := paperExam(t, st)
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	s, answers, job := debriefed(t, st, papers[0], qs, now, 2, 4)
	at := s.SubmittedAt.Add(5 * time.Minute)
	first, _, err := st.ApplyDebrief(ctx, s.ID, job, "Read the qualifiers first.",
		[]store.DebriefMistake{{Key: "c1:n1", AnswerID: answers[1].ID, SubtopicID: qs[1].SubtopicID, Belief: "a read replica takes writes", Correction: "only the primary takes writes"}},
		[]store.DebriefLookAlike{{MirrorsID: qs[1].ID, SubtopicID: qs[1].SubtopicID, Question: lookAlike("A look-alike of question 2?", "c1:n1")}},
		[]store.Dispute{{Position: 5, QuestionID: qs[4].ID, Reason: "Option B also meets the requirements."}}, at)
	if err != nil || len(first) != 1 {
		t.Fatalf("first debrief: added %d, %v", len(first), err)
	}
	stored, _ := st.Sitting(ctx, s.ID)
	before, _ := st.Mistakes(ctx, ex.TopicID)
	stems := stemCount(t, st, "example")

	added, dropped, err := st.ApplyDebrief(ctx, s.ID, job, "A second debrief.",
		[]store.DebriefMistake{{Key: "c1:n1", AnswerID: answers[3].ID, SubtopicID: qs[3].SubtopicID, Belief: "a bigger instance is always faster", Correction: "measure it first"}},
		[]store.DebriefLookAlike{{MirrorsID: qs[3].ID, SubtopicID: qs[3].SubtopicID, Question: lookAlike("A second debrief's look-alike of question 4?", "c1:n1")}},
		[]store.Dispute{{Position: 1, QuestionID: qs[0].ID, Reason: "A second debrief's dispute."}}, at.Add(time.Hour))
	if !errors.Is(err, store.ErrDebriefStored) || err.Error() != "this sitting already has its debrief" || added != nil || dropped != nil {
		t.Fatalf("a second debrief: added %d, dropped %+v, %v; want ErrDebriefStored", len(added), dropped, err)
	}
	if got, _ := st.Sitting(ctx, s.ID); !reflect.DeepEqual(got, stored) {
		t.Fatalf("the sitting after a refused debrief %+v, want %+v", got, stored)
	}
	if got, _ := st.Mistakes(ctx, ex.TopicID); !reflect.DeepEqual(got, before) {
		t.Fatalf("the mistakes after a refused debrief %+v, want %+v", got, before)
	}
	if got := stemCount(t, st, "example"); got != stems {
		t.Fatalf("%d questions after a refused debrief, want %d", got, stems)
	}
	if got, _ := st.SittingLookAlikes(ctx, s.ID); !slices.Equal(ids(got), ids(first)) {
		t.Fatalf("the sitting's look-alikes %v, want the first debrief's %v", ids(got), ids(first))
	}
}

// A sitting has one debrief job: retrying a failed one while the latest is
// queued, running or done returns the latest.
func TestRetryDebriefJobReturnsLatest(t *testing.T) {
	st := storetest.New(t)
	card := "You asked Claude to debrief EX-100 paper 1."
	failedJob := func(sittingID int64) int64 {
		t.Helper()
		id, err := st.CreateChatJob(ctx, card, "request", store.JobRequest{Kind: store.JobDebrief, SittingID: sittingID})
		if err != nil {
			t.Fatal(err)
		}
		if j, _ := st.ClaimJob(ctx); j == nil || j.ID != id {
			t.Fatalf("claimed %+v, want job %d", j, id)
		}
		if err := st.FailJob(ctx, id, "Claude stopped before finishing."); err != nil {
			t.Fatal(err)
		}
		return id
	}
	failed := failedJob(7)
	latest, err := st.CreateChatJob(ctx, card, "request", store.JobRequest{Kind: store.JobDebrief, SittingID: 7})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := st.ChatHistory(ctx, 50)
	retry := func(when string) {
		t.Helper()
		if got, err := st.RetryJob(ctx, failed); err != nil || got != latest {
			t.Fatalf("retry while the latest is %s: job %d, %v; want %d", when, got, err, latest)
		}
	}
	retry("queued")
	if after, _ := st.ChatHistory(ctx, 50); len(after) != len(before) {
		t.Fatalf("the retry added %d chat messages", len(after)-len(before))
	}
	if j, _ := st.ClaimJob(ctx); j == nil || j.ID != latest {
		t.Fatalf("claimed %+v, want the latest job %d", j, latest)
	}
	if j, _ := st.ClaimJob(ctx); j != nil {
		t.Fatalf("a second debrief job was queued: %+v", j)
	}
	retry("running")
	if err := st.FinishJob(ctx, latest, store.JobResult{}, "Your debrief is ready."); err != nil {
		t.Fatal(err)
	}
	retry("done")
	if j, _ := st.ClaimJob(ctx); j != nil {
		t.Fatalf("a retry queued a job: %+v", j)
	}

	// Another sitting's debrief doesn't stand in the way.
	other := failedJob(8)
	again, err := st.RetryJob(ctx, other)
	if err != nil || again == other || again == latest {
		t.Fatalf("retry of sitting 8's debrief gave job %d, %v", again, err)
	}
	if j, _ := st.Job(ctx, again); j.Status != "queued" || j.Request.Kind != store.JobDebrief || j.Request.SittingID != 8 {
		t.Fatalf("the retry is a new queued debrief job for sitting 8: %+v", j)
	}
}
