package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/format"
	"quizroom/internal/store/storetest"
)

func TestMigration004Constraints(t *testing.T) {
	st, url := storetest.Open(t)
	docker := topic(t, st, "docker")
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	var sub int64
	if err := conn.QueryRow(ctx, `SELECT id FROM subtopics WHERE topic_id = $1 LIMIT 1`, docker.ID).Scan(&sub); err != nil {
		t.Fatal(err)
	}
	insertQ := func(kind, status, key string) error {
		_, err := conn.Exec(ctx, `INSERT INTO questions (topic_id, subtopic_id, kind, stem, stem_key, difficulty, b, status, options)
			VALUES ($1, $2, $3, $4, $4, 5, 0, $5, '[]')`, docker.ID, sub, kind, key, status)
		return err
	}
	if err := insertQ("choose", "held", "held choose question"); err != nil {
		t.Fatalf("choose/held question: %v", err)
	}
	if err := insertQ("essay", "active", "essay question"); err == nil || !strings.Contains(err.Error(), "questions_kind_check") {
		t.Fatalf("kind essay: %v, want questions_kind_check", err)
	}

	if _, err := conn.Exec(ctx, `INSERT INTO mistakes (topic_id, subtopic_id, belief, correction, source, status)
		VALUES ($1, $2, 'a belief', 'a correction', 'quiz', 'active')`, docker.ID, sub); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE mistakes SET source = 'exam'`); err != nil {
		t.Fatalf("source exam: %v", err)
	}

	if _, err := conn.Exec(ctx, `INSERT INTO quizzes (topic_id, length, target, started_at, skill_before, kind)
		VALUES ($1, 5, 0.75, now(), 1.5, 'drill')`, docker.ID); err != nil {
		t.Fatalf("drill quiz: %v", err)
	}

	var examID, paperID int64
	if err := conn.QueryRow(ctx, `INSERT INTO exams (topic_id, code, name, minutes, pass_mark, pass_scale, difficulty_min, difficulty_max)
		VALUES ($1, 'X-1', 'Exam', 60, 70, 100, 3, 8) RETURNING id`, docker.ID).Scan(&examID); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `INSERT INTO papers (exam_id, number) VALUES ($1, 1) RETURNING id`, examID).Scan(&paperID); err != nil {
		t.Fatal(err)
	}
	sit := func(submitted bool) error {
		sql := `INSERT INTO sittings (paper_id, started_at, deadline) VALUES ($1, now(), now())`
		if submitted {
			sql = `INSERT INTO sittings (paper_id, started_at, deadline, submitted_at) VALUES ($1, now(), now(), now())`
		}
		_, err := conn.Exec(ctx, sql, paperID)
		return err
	}
	if err := sit(false); err != nil {
		t.Fatal(err)
	}
	if err := sit(true); err != nil {
		t.Fatalf("a submitted sitting beside an open one: %v", err)
	}
	if err := sit(false); err == nil || !strings.Contains(err.Error(), "sittings_one_open") {
		t.Fatalf("second open sitting: %v, want sittings_one_open", err)
	}

	rows, err := conn.Query(ctx, `SELECT * FROM question_seen`)
	if err != nil {
		t.Fatalf("question_seen: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("question_seen: %v", err)
	}
}

func TestHeldQuestionsStayOutOfPractice(t *testing.T) {
	st, url := storetest.Open(t)
	docker := topic(t, st, "docker")
	qs := storetest.AddQuestions(t, st, "docker", "compose", 8, 4)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	held := map[string]bool{}
	for _, q := range qs[:3] {
		if _, err := conn.Exec(ctx, `UPDATE questions SET status = 'held' WHERE id = $1`, q.ID); err != nil {
			t.Fatal(err)
		}
		held[q.Stem] = true
	}
	// A held question shown an hour ago still isn't resting: it isn't in the
	// bank at all, so BackAt below must leave it out.
	show(t, st, newQuiz(t, st, docker.ID, now.Add(-time.Hour)), qs[0].ID, 1, now.Add(-time.Hour))

	el, err := st.Eligible(ctx, docker.ID, 0, now)
	if err != nil || len(el) != 5 {
		t.Fatalf("eligible: %d, err %v, want 5", len(el), err)
	}
	if n, err := st.CountQuestions(ctx, docker.ID); err != nil || n != 5 {
		t.Fatalf("CountQuestions = %d, err %v, want 5", n, err)
	}
	if back, err := st.BackAt(ctx, docker.ID, now); err != nil || back != nil {
		t.Fatalf("BackAt = %v, err %v, want nil", back, err)
	}
	stems, err := st.RecentStems(ctx, docker.ID, 20)
	if err != nil || len(stems) != 5 {
		t.Fatalf("RecentStems: %d, err %v, want 5", len(stems), err)
	}
	for _, s := range stems {
		if held[s] {
			t.Fatalf("RecentStems returned a held stem: %q", s)
		}
	}

	known, err := st.Known(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(known.StemKeys["docker"]) != 8 {
		t.Fatalf("Known stem keys = %d, want all 8", len(known.StemKeys["docker"]))
	}
	reply := format.Reply{Questions: []format.Question{{
		Topic: "docker", Subtopic: "compose", Kind: format.Single, Difficulty: 4, Stem: qs[0].Stem,
		Options: []format.Option{
			{Text: "right", Correct: true, Explanation: "this one is right"},
			{Text: "wrong one", Explanation: "not this"},
			{Text: "wrong two", Explanation: "not this either"},
			{Text: "wrong three", Explanation: "nor this"},
		},
	}}}
	clean := format.Validate(reply, known)
	if len(clean.Questions) != 0 || len(clean.Dropped) != 1 || clean.Dropped[0].Reason != format.ReasonDuplicate {
		t.Fatalf("a held stem repeated: questions %d, dropped %+v", len(clean.Questions), clean.Dropped)
	}
}
