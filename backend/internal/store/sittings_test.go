package store_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/mistakes"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// sittingPapers stores n papers of paperExam and returns them with each
// paper's questions by position.
func sittingPapers(t *testing.T, st *store.Store, ex store.Exam, n int) ([]store.Paper, [][]store.Question) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := st.StorePaper(ctx, ex.ID, 0, paperQuestions(ex, fmt.Sprintf("p%d", i+1)), now); err != nil {
			t.Fatal(err)
		}
	}
	papers, err := st.ExamPapers(ctx, ex.ID)
	if err != nil || len(papers) != n {
		t.Fatalf("%v %+v", err, papers)
	}
	var qs [][]store.Question
	for _, p := range papers {
		got, err := st.PaperQuestions(ctx, p.ID)
		if err != nil || len(got) != 5 {
			t.Fatalf("%v: %d questions", err, len(got))
		}
		qs = append(qs, got)
	}
	return papers, qs
}

// unanswered is one answer per question at positions 1..n, with the options
// in reverse order.
func unanswered(qs []store.Question) []store.SittingAnswer {
	out := make([]store.SittingAnswer, len(qs))
	for i, q := range qs {
		order := make([]int, len(q.Options))
		for j := range order {
			order[j] = len(order) - 1 - j
		}
		out[i] = store.SittingAnswer{Position: i + 1, QuestionID: q.ID, OptionOrder: order}
	}
	return out
}

// noChange is a compute that scores nothing and changes nothing.
func noChange(store.SubmitState) (store.SubmitUpdate, error) { return store.SubmitUpdate{}, nil }

func TestCreateSittingOneOpenAndResit(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	papers, qs := sittingPapers(t, st, ex, 2)
	deadline := now.Add(130 * time.Minute)

	answers := unanswered(qs[0])
	first, err := st.CreateSitting(ctx, papers[0].ID, now, deadline, answers)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == 0 || first.PaperID != papers[0].ID || !first.StartedAt.Equal(now) || !first.Deadline.Equal(deadline) ||
		first.SubmittedAt != nil || first.TimedOut || first.Resit || first.Debrief != "" || first.Disputes == nil || len(first.Disputes) != 0 {
		t.Fatalf("first sitting %+v", first)
	}
	if got, err := st.Sitting(ctx, first.ID); err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("Sitting = %+v, %v; want %+v", got, err, first)
	}
	stored, err := st.SittingAnswers(ctx, first.ID)
	if err != nil || len(stored) != 5 {
		t.Fatalf("%v %+v", err, stored)
	}
	for i, a := range stored {
		if a.ID == 0 || a.SittingID != first.ID || a.Position != i+1 || a.QuestionID != qs[0][i].ID ||
			!slices.Equal(a.OptionOrder, answers[i].OptionOrder) || a.Chosen == nil || len(a.Chosen) != 0 || a.Marked ||
			a.AnsweredAt != nil || a.Correct != nil {
			t.Fatalf("answer %d: %+v", i+1, a)
		}
	}
	if open, err := st.OpenSitting(ctx); err != nil || open == nil || open.ID != first.ID {
		t.Fatalf("open sitting %+v, %v", open, err)
	}

	for i, p := range papers {
		_, err := st.CreateSitting(ctx, p.ID, now, deadline, unanswered(qs[i]))
		if !errors.Is(err, store.ErrSittingOpen) || err.Error() != "finish or submit your open sitting first" {
			t.Fatalf("a second open sitting, on paper %d: %v", p.Number, err)
		}
	}
	if got, _ := st.PaperSittings(ctx, papers[1].ID); len(got) != 0 {
		t.Fatalf("a refused sitting was stored: %+v", got)
	}

	if _, err := st.SubmitSitting(ctx, first.ID, now.Add(time.Hour), false, noChange); err != nil {
		t.Fatal(err)
	}
	if open, err := st.OpenSitting(ctx); err != nil || open != nil {
		t.Fatalf("open sitting after submitting: %+v, %v", open, err)
	}
	later := now.Add(2 * time.Hour)
	resit, err := st.CreateSitting(ctx, papers[0].ID, later, later.Add(130*time.Minute), unanswered(qs[0]))
	if err != nil || !resit.Resit {
		t.Fatalf("resit %+v, %v", resit, err)
	}
	sittings, err := st.PaperSittings(ctx, papers[0].ID)
	if err != nil || len(sittings) != 2 || sittings[0].ID != resit.ID || sittings[1].ID != first.ID || sittings[1].SubmittedAt == nil {
		t.Fatalf("paper 1's sittings, newest first: %v %+v", err, sittings)
	}

	// A resit is a resit of the same paper: paper 2 has never been sat.
	if _, err := st.SubmitSitting(ctx, resit.ID, later.Add(time.Hour), false, noChange); err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateSitting(ctx, papers[1].ID, later, later.Add(130*time.Minute), unanswered(qs[1]))
	if err != nil || other.Resit || other.PaperID != papers[1].ID {
		t.Fatalf("paper 2's first sitting %+v, %v", other, err)
	}

	if _, err := st.Sitting(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown sitting: %v", err)
	}
	if _, err := st.SubmitSitting(ctx, other.ID, later.Add(time.Hour), false, noChange); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSitting(ctx, 999999, later, later, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown paper: %v", err)
	}
}

// A start racing a submit of the paper's open sitting waits for the submit to
// commit, then counts it: the new sitting is a resit.
func TestCreateSittingAfterARacingSubmitIsAResit(t *testing.T) {
	st, url := storetest.Open(t)
	ex := paperExam(t, st)
	papers, qs := sittingPapers(t, st, ex, 1)
	first, err := st.CreateSitting(ctx, papers[0].ID, now, now.Add(130*time.Minute), unanswered(qs[0]))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// A submit of the first sitting, between its last write and its commit.
	submit, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = submit.Rollback(ctx) }()
	if _, err := submit.Exec(ctx, `UPDATE sittings SET submitted_at = $2 WHERE id = $1`, first.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	type result struct {
		sit store.Sitting
		err error
	}
	done := make(chan result, 1)
	go func() {
		later := now.Add(2 * time.Hour)
		sit, err := st.CreateSitting(ctx, papers[0].ID, later, later.Add(130*time.Minute), unanswered(qs[0]))
		done <- result{sit, err}
	}()
	waitBlocked(t, url, conn.PgConn().PID())
	if err := submit.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.sit.ID == first.ID || !r.sit.Resit {
		t.Fatalf("the sitting started as the first was submitted: %+v, %v; want a resit", r.sit, r.err)
	}
	if got, err := st.Sitting(ctx, r.sit.ID); err != nil || !reflect.DeepEqual(got, r.sit) {
		t.Fatalf("stored %+v, %v; want %+v", got, err, r.sit)
	}
}

func TestSaveSittingAnswer(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	papers, qs := sittingPapers(t, st, ex, 1)
	s, err := st.CreateSitting(ctx, papers[0].ID, now, now.Add(time.Hour), unanswered(qs[0]))
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(time.Minute)
	a, err := st.SaveSittingAnswer(ctx, s.ID, 3, []int{0, 2}, false, at)
	if err != nil || a.Position != 3 || a.QuestionID != qs[0][2].ID || !slices.Equal(a.Chosen, []int{0, 2}) || a.Marked ||
		a.AnsweredAt == nil || !a.AnsweredAt.Equal(at) {
		t.Fatalf("saved %+v, %v", a, err)
	}
	// An empty choice clears the answer, and the mark is saved with it.
	a, err = st.SaveSittingAnswer(ctx, s.ID, 3, []int{}, true, at.Add(time.Minute))
	if err != nil || a.Chosen == nil || len(a.Chosen) != 0 || !a.Marked || a.AnsweredAt != nil {
		t.Fatalf("cleared %+v, %v", a, err)
	}
	if a, err := st.SaveSittingAnswer(ctx, s.ID, 1, nil, false, at); err != nil || a.Chosen == nil || len(a.Chosen) != 0 || a.AnsweredAt != nil {
		t.Fatalf("no choice at all: %+v, %v", a, err)
	}
	stored, _ := st.SittingAnswers(ctx, s.ID)
	if got := stored[2]; !got.Marked || len(got.Chosen) != 0 || got.AnsweredAt != nil {
		t.Fatalf("stored %+v", got)
	}

	if _, err := st.SaveSittingAnswer(ctx, s.ID, 6, []int{0}, false, at); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("position 6 of 5: %v", err)
	}
	if _, err := st.SaveSittingAnswer(ctx, 999999, 1, []int{0}, false, at); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown sitting: %v", err)
	}
	if _, err := st.SubmitSitting(ctx, s.ID, at, false, noChange); err != nil {
		t.Fatal(err)
	}
	_, err = st.SaveSittingAnswer(ctx, s.ID, 1, []int{0}, false, at)
	if !errors.Is(err, store.ErrSittingClosed) || err.Error() != "this sitting has been submitted" {
		t.Fatalf("after submitting: %v", err)
	}
}

func TestSubmitSittingWritesOnce(t *testing.T) {
	st, url := storetest.Open(t)
	ex := paperExam(t, st)
	m, _, err := st.AddMistake(ctx, "example", "objective-1", "the cheapest option is always right", "read the requirements first", mistakes.Chat, now)
	if err != nil {
		t.Fatal(err)
	}
	pq := paperQuestions(ex, "one")
	pq[1].Question.Options[1].Mistake = fmt.Sprintf("m%d", m.ID)
	if _, err := st.StorePaper(ctx, ex.ID, 0, pq, now); err != nil {
		t.Fatal(err)
	}
	papers, _ := st.ExamPapers(ctx, ex.ID)
	qs, _ := st.PaperQuestions(ctx, papers[0].ID)
	s, err := st.CreateSitting(ctx, papers[0].ID, now, now.Add(time.Hour), unanswered(qs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveSittingAnswer(ctx, s.ID, 2, []int{1}, false, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ratingBefore, _ := st.Rating(ctx, ex.TopicID)

	// A compute that fails stores nothing.
	if _, err := st.SubmitSitting(ctx, s.ID, now, false, func(store.SubmitState) (store.SubmitUpdate, error) {
		return store.SubmitUpdate{}, errors.New("no")
	}); err == nil || err.Error() != "no" {
		t.Fatalf("failing compute: %v", err)
	}
	if got, _ := st.Sitting(ctx, s.ID); got.SubmittedAt != nil {
		t.Fatalf("a failed submit was stored: %+v", got)
	}

	at := now.Add(30 * time.Minute)
	calls := 0
	var seen store.SubmitState
	compute := func(state store.SubmitState) (store.SubmitUpdate, error) {
		calls++
		seen = state
		upd := store.SubmitUpdate{Correct: map[int64]bool{}}
		for _, a := range state.Answers {
			upd.Correct[a.ID] = a.Position != 2
		}
		miss := state.Answers[1]
		upd.Changes = []store.SittingMistakeChange{{AnswerID: miss.ID,
			Change: store.MistakeChange{ID: m.ID, State: mistakes.Hit(at), Event: mistakes.HitEvent}}}
		upd.Release = []int64{miss.QuestionID}
		upd.Debrief = &store.JobRequest{Kind: store.JobDebrief, SittingID: state.Sitting.ID}
		upd.DebriefCard = "You asked Claude to debrief EX-100 paper 1."
		return upd, nil
	}
	already, err := st.SubmitSitting(ctx, s.ID, at, false, compute)
	if err != nil || already || calls != 1 {
		t.Fatalf("already %v, calls %d, %v", already, calls, err)
	}
	if seen.Sitting.ID != s.ID || seen.Sitting.SubmittedAt != nil || len(seen.Answers) != 5 || seen.Answers[4].Position != 5 ||
		!slices.Equal(seen.Answers[1].Chosen, []int{1}) || len(seen.Questions) != 5 || seen.Questions[qs[1].ID].Status != "held" ||
		len(seen.Mistakes) != 1 || seen.Mistakes[m.ID].Belief != m.Belief {
		t.Fatalf("compute saw %+v", seen)
	}

	got, _ := st.Sitting(ctx, s.ID)
	if got.SubmittedAt == nil || !got.SubmittedAt.Equal(at) || got.TimedOut {
		t.Fatalf("submitted sitting %+v", got)
	}
	stored, _ := st.SittingAnswers(ctx, s.ID)
	for _, a := range stored {
		if a.Correct == nil || *a.Correct != (a.Position != 2) {
			t.Fatalf("answer %d: correct %v", a.Position, a.Correct)
		}
	}
	after, _ := st.PaperQuestions(ctx, papers[0].ID)
	for i, q := range after {
		want := "held"
		if i == 1 {
			want = "active"
		}
		if q.Status != want || q.B != qs[i].B || q.N != qs[i].N {
			t.Fatalf("question %d: status %q (want %q), b %v n %d", i+1, q.Status, want, q.B, q.N)
		}
	}
	if r, _ := st.Rating(ctx, ex.TopicID); r.Theta != ratingBefore.Theta || r.N != ratingBefore.N {
		t.Fatalf("rating moved: %+v → %+v", ratingBefore, r)
	}
	mm, _ := st.Mistake(ctx, m.ID)
	if mm.Hits != 1 || mm.Status != "active" || mm.DueAt == nil || !mm.DueAt.Equal(at) {
		t.Fatalf("mistake after the hit: %+v", mm)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var answerID, sittingAnswerID *int64
	var kind string
	var happened time.Time
	if err := conn.QueryRow(ctx, `SELECT answer_id, sitting_answer_id, kind, happened_at FROM mistake_events WHERE mistake_id = $1`, m.ID).
		Scan(&answerID, &sittingAnswerID, &kind, &happened); err != nil {
		t.Fatal(err)
	}
	if answerID != nil || sittingAnswerID == nil || *sittingAnswerID != stored[1].ID || kind != "hit" || !happened.Equal(at) {
		t.Fatalf("event: answer %v, sitting answer %v (want %d), %s at %v", answerID, sittingAnswerID, stored[1].ID, kind, happened)
	}
	job, err := st.LatestDebriefJob(ctx, s.ID)
	if err != nil || job == nil || job.Status != "queued" || job.Request.Kind != store.JobDebrief || job.Request.SittingID != s.ID {
		t.Fatalf("debrief job %+v, %v", job, err)
	}
	h, _ := st.ChatHistory(ctx, 10)
	if len(h) != 1 || h[0].Role != "user" || h[0].Kind != "request" || h[0].Text != "You asked Claude to debrief EX-100 paper 1." ||
		h[0].JobID == nil || *h[0].JobID != job.ID {
		t.Fatalf("chat %+v", h)
	}

	// Submitting again changes nothing and doesn't call compute.
	already, err = st.SubmitSitting(ctx, s.ID, at.Add(time.Hour), true, compute)
	if err != nil || !already || calls != 1 {
		t.Fatalf("second submit: already %v, calls %d, %v", already, calls, err)
	}
	if again, _ := st.Sitting(ctx, s.ID); !again.SubmittedAt.Equal(at) || again.TimedOut {
		t.Fatalf("second submit changed the sitting: %+v", again)
	}
	if mm, _ := st.Mistake(ctx, m.ID); mm.Hits != 1 {
		t.Fatalf("second submit added a hit: %+v", mm)
	}
	if h, _ := st.ChatHistory(ctx, 10); len(h) != 1 {
		t.Fatalf("second submit queued another debrief: %+v", h)
	}
	if _, err := st.SubmitSitting(ctx, 999999, at, false, compute); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown sitting: %v", err)
	}
}

func TestOverdueSittings(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	papers, qs := sittingPapers(t, st, ex, 1)
	deadline := now.Add(time.Hour)
	s, err := st.CreateSitting(ctx, papers[0].ID, now, deadline, unanswered(qs[0]))
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := st.OverdueSittings(ctx, deadline); err != nil || len(ids) != 0 {
		t.Fatalf("overdue at its deadline: %v %v", ids, err)
	}
	if ids, err := st.OverdueSittings(ctx, deadline.Add(time.Second)); err != nil || !slices.Equal(ids, []int64{s.ID}) {
		t.Fatalf("overdue a second after its deadline: %v %v", ids, err)
	}
	if _, err := st.SubmitSitting(ctx, s.ID, deadline.Add(time.Minute), true, noChange); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Sitting(ctx, s.ID); !got.TimedOut || got.SubmittedAt == nil {
		t.Fatalf("timed out sitting %+v", got)
	}
	if ids, err := st.OverdueSittings(ctx, deadline.Add(time.Hour)); err != nil || len(ids) != 0 {
		t.Fatalf("a submitted sitting is never overdue: %v %v", ids, err)
	}
}

func TestLatestDebriefJob(t *testing.T) {
	st := storetest.New(t)
	if j, err := st.LatestDebriefJob(ctx, 7); err != nil || j != nil {
		t.Fatalf("no jobs yet: %+v, %v", j, err)
	}
	first, err := st.CreateChatJob(ctx, "You asked Claude to debrief EX-100 paper 1.", "request", store.JobRequest{Kind: store.JobDebrief, SittingID: 7})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []store.JobRequest{{Kind: store.JobDebrief, SittingID: 8}, {Kind: store.JobPaper, ExamID: 7}, {Text: "hello"}} {
		if _, err := st.CreateChatJob(ctx, "another job", "request", req); err != nil {
			t.Fatal(err)
		}
	}
	if j, err := st.LatestDebriefJob(ctx, 7); err != nil || j == nil || j.ID != first {
		t.Fatalf("latest %+v, %v; want job %d", j, err, first)
	}
	if j, _ := st.ClaimJob(ctx); j == nil || j.ID != first {
		t.Fatalf("claimed %+v", j)
	}
	if err := st.FailJob(ctx, first, "Claude stopped"); err != nil {
		t.Fatal(err)
	}
	retry, err := st.RetryJob(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if j, err := st.LatestDebriefJob(ctx, 7); err != nil || j == nil || j.ID != retry || j.Status != "queued" {
		t.Fatalf("after a retry: %+v, %v; want job %d", j, err, retry)
	}
}

// A miss released at submit rests 7 days from the sitting. A sitting's answers
// count as seen once it is submitted, at its submitted_at, and not before.
func TestReleasedMissRestsSevenDays(t *testing.T) {
	st, url := storetest.Open(t)
	ex := paperExam(t, st)
	papers, all := sittingPapers(t, st, ex, 1)
	qs := all[0]
	bank := storetest.AddQuestions(t, st, "example", "objective-1", 1, 5)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	paperIDs := make([]int64, len(qs))
	for i, q := range qs {
		paperIDs[i] = q.ID
	}
	seen := func() map[int64][]time.Time {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT question_id, seen_at FROM question_seen WHERE question_id = ANY($1)`, paperIDs)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[int64][]time.Time{}
		for rows.Next() {
			var id int64
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				t.Fatal(err)
			}
			out[id] = append(out[id], at)
		}
		return out
	}

	s, err := st.CreateSitting(ctx, papers[0].ID, now, now.Add(130*time.Minute), unanswered(qs))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveSittingAnswer(ctx, s.ID, 2, []int{1}, false, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 0 {
		t.Fatalf("an open sitting's answers are not seen yet: %v", got)
	}

	submitted := now.Add(2 * time.Hour)
	miss := qs[1]
	if _, err := st.SubmitSitting(ctx, s.ID, submitted, false, func(state store.SubmitState) (store.SubmitUpdate, error) {
		upd := store.SubmitUpdate{Correct: map[int64]bool{}}
		for _, a := range state.Answers {
			upd.Correct[a.ID] = a.QuestionID != miss.ID
		}
		upd.Release = []int64{miss.ID}
		return upd, nil
	}); err != nil {
		t.Fatal(err)
	}
	got := seen()
	for _, q := range qs {
		if len(got[q.ID]) != 1 || !got[q.ID][0].Equal(submitted) {
			t.Fatalf("question %d seen at %v, want once at %v", q.ID, got[q.ID], submitted)
		}
	}

	eligible := func(at time.Time) map[int64]bool {
		t.Helper()
		el, err := st.Eligible(ctx, ex.TopicID, 0, at)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]bool{}
		for _, e := range el {
			out[e.ID] = e.NeverSeen
		}
		return out
	}
	week := 7 * 24 * time.Hour
	if got := eligible(submitted.Add(week - time.Minute)); !reflect.DeepEqual(got, map[int64]bool{bank[0].ID: true}) {
		t.Fatalf("a minute before the 7 days are up (id → never seen): %v", got)
	}
	if got := eligible(submitted.Add(week + time.Minute)); !reflect.DeepEqual(got, map[int64]bool{bank[0].ID: true, miss.ID: false}) {
		t.Fatalf("a minute after (id → never seen): %v", got)
	}
	if back, err := st.BackAt(ctx, ex.TopicID, submitted.Add(24*time.Hour)); err != nil || back == nil || !back.Equal(submitted.Add(week)) {
		t.Fatalf("BackAt = %v, %v; want %v", back, err, submitted.Add(week))
	}
	if n, err := st.CountQuestions(ctx, ex.TopicID); err != nil || n != 2 {
		t.Fatalf("bank %d, %v; want the bank question and the released miss", n, err)
	}
}
