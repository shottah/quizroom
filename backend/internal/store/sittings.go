package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"quizroom/internal/mistakes"
)

// ErrSittingOpen is a start while another sitting is open: only one sitting
// can be open at a time.
var ErrSittingOpen = errors.New("finish or submit your open sitting first")

// ErrSittingClosed is a change to a sitting that has been submitted.
var ErrSittingClosed = errors.New("this sitting has been submitted")

// oneOpen is the index that keeps one sitting open at a time.
const oneOpen = "sittings_one_open"

// Dispute is a question whose key the debrief thinks is wrong, and why.
type Dispute struct {
	Position   int    `json:"position"`
	QuestionID int64  `json:"question_id"`
	Reason     string `json:"reason"`
}

// Sitting is one sitting of a paper: its clock, how it was submitted, and the
// debrief's text and disputes.
type Sitting struct {
	ID          int64      `json:"id"`
	PaperID     int64      `json:"paper_id"`
	StartedAt   time.Time  `json:"started_at"`
	Deadline    time.Time  `json:"deadline"`
	SubmittedAt *time.Time `json:"submitted_at"`
	TimedOut    bool       `json:"timed_out"` // submitted because time ran out, not by a press
	Resit       bool       `json:"resit"`     // the paper had a submitted sitting before this one
	Debrief     string     `json:"debrief"`
	Disputes    []Dispute  `json:"disputes"`
}

// SittingAnswer is one question of a sitting: its options in the order shown,
// the learner's choice and review mark, and once submitted whether it was
// right.
type SittingAnswer struct {
	ID          int64      `json:"id"`
	SittingID   int64      `json:"sitting_id"`
	Position    int        `json:"position"`
	QuestionID  int64      `json:"question_id"`
	OptionOrder []int      `json:"option_order"`
	Chosen      []int      `json:"chosen"`
	Marked      bool       `json:"marked"`
	AnsweredAt  *time.Time `json:"answered_at"` // nil while nothing is ticked
	Correct     *bool      `json:"correct"`     // nil until submitted, and for a question voided by then
}

const sittingCols = `id, paper_id, started_at, deadline, submitted_at, timed_out, resit, debrief, disputes`

func scanSitting(row interface{ Scan(...any) error }) (Sitting, error) {
	var s Sitting
	err := row.Scan(&s.ID, &s.PaperID, &s.StartedAt, &s.Deadline, &s.SubmittedAt, &s.TimedOut, &s.Resit, &s.Debrief, &s.Disputes)
	if s.Disputes == nil {
		s.Disputes = []Dispute{}
	}
	return s, err
}

const sittingAnswerCols = `id, sitting_id, position, question_id, option_order, chosen, marked, answered_at, correct`

func scanSittingAnswer(row interface{ Scan(...any) error }) (SittingAnswer, error) {
	var a SittingAnswer
	err := row.Scan(&a.ID, &a.SittingID, &a.Position, &a.QuestionID, &a.OptionOrder, &a.Chosen, &a.Marked, &a.AnsweredAt, &a.Correct)
	if a.Chosen == nil {
		a.Chosen = []int{}
	}
	return a, err
}

func sittingAnswers(ctx context.Context, q querier, sittingID int64) ([]SittingAnswer, error) {
	rows, err := q.Query(ctx, `SELECT `+sittingAnswerCols+` FROM sitting_answers WHERE sitting_id = $1 ORDER BY position`, sittingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SittingAnswer{}
	for rows.Next() {
		a, err := scanSittingAnswer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateSitting starts a sitting of a paper, with its answers unanswered, in
// one transaction. It's a resit when the paper has another sitting that's
// submitted, counted after the insert: the insert waits for a submit of the
// open sitting to commit, so a start racing that submit counts it. It returns
// ErrSittingOpen while another sitting is open, and ErrNotFound for a paper
// that doesn't exist.
func (s *Store) CreateSitting(ctx context.Context, paperID int64, at, deadline time.Time, answers []SittingAnswer) (Sitting, error) {
	var sit Sitting
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT true FROM papers WHERE id = $1`, paperID).Scan(&found); err != nil {
			return notFound(err)
		}
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO sittings (paper_id, started_at, deadline) VALUES ($1, $2, $3) RETURNING id`,
			paperID, at, deadline).Scan(&id)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == oneOpen {
			return ErrSittingOpen
		}
		if err != nil {
			return err
		}
		// A statement of its own, so its snapshot is taken after the insert.
		if sit, err = scanSitting(tx.QueryRow(ctx, `UPDATE sittings SET resit = EXISTS (SELECT 1 FROM sittings s
			WHERE s.paper_id = $2 AND s.id <> $1 AND s.submitted_at IS NOT NULL) WHERE id = $1 RETURNING `+sittingCols, id, paperID)); err != nil {
			return err
		}
		for _, a := range answers {
			if _, err := tx.Exec(ctx, `INSERT INTO sitting_answers (sitting_id, position, question_id, option_order) VALUES ($1, $2, $3, $4)`,
				sit.ID, a.Position, a.QuestionID, a.OptionOrder); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Sitting{}, err
	}
	return sit, nil
}

// Sitting returns one sitting, or ErrNotFound.
func (s *Store) Sitting(ctx context.Context, id int64) (Sitting, error) {
	sit, err := scanSitting(s.pool.QueryRow(ctx, `SELECT `+sittingCols+` FROM sittings WHERE id = $1`, id))
	return sit, notFound(err)
}

// SittingAnswers are a sitting's answers by position.
func (s *Store) SittingAnswers(ctx context.Context, id int64) ([]SittingAnswer, error) {
	return sittingAnswers(ctx, s.pool, id)
}

// OpenSitting is the sitting not yet submitted, or nil. There's at most one.
func (s *Store) OpenSitting(ctx context.Context) (*Sitting, error) {
	sit, err := scanSitting(s.pool.QueryRow(ctx, `SELECT `+sittingCols+` FROM sittings WHERE submitted_at IS NULL LIMIT 1`))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sit, nil
}

// PaperSittings are a paper's sittings, newest first.
func (s *Store) PaperSittings(ctx context.Context, paperID int64) ([]Sitting, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+sittingCols+` FROM sittings WHERE paper_id = $1 ORDER BY started_at DESC, id DESC`, paperID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Sitting{}
	for rows.Next() {
		sit, err := scanSitting(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sit)
	}
	return out, rows.Err()
}

// SaveSittingAnswer saves the learner's choice and review mark at one position
// of an open sitting. answered_at is at when something is ticked; an empty
// choice clears the answer. It returns ErrSittingClosed once the sitting has
// been submitted, and ErrNotFound for a sitting or position that doesn't
// exist.
func (s *Store) SaveSittingAnswer(ctx context.Context, sittingID int64, position int, chosen []int, marked bool, at time.Time) (SittingAnswer, error) {
	if chosen == nil {
		chosen = []int{}
	}
	var answeredAt *time.Time
	if len(chosen) > 0 {
		answeredAt = &at
	}
	var a SittingAnswer
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The share lock waits for a submit that's scoring the sitting, and
		// holds the next one off until this save is in.
		var submitted *time.Time
		if err := tx.QueryRow(ctx, `SELECT submitted_at FROM sittings WHERE id = $1 FOR SHARE`, sittingID).Scan(&submitted); err != nil {
			return notFound(err)
		}
		if submitted != nil {
			return ErrSittingClosed
		}
		var err error
		a, err = scanSittingAnswer(tx.QueryRow(ctx, `UPDATE sitting_answers SET chosen = $3, marked = $4, answered_at = $5
			WHERE sitting_id = $1 AND position = $2 RETURNING `+sittingAnswerCols, sittingID, position, chosen, marked, answeredAt))
		return notFound(err)
	})
	if err != nil {
		return SittingAnswer{}, err
	}
	return a, nil
}

// OverdueSittings are the open sittings whose deadline is before now.
func (s *Store) OverdueSittings(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM sittings WHERE submitted_at IS NULL AND deadline < $1 ORDER BY id`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// SubmitState is everything scoring a sitting depends on.
type SubmitState struct {
	Sitting   Sitting
	Answers   []SittingAnswer    // by position
	Questions map[int64]Question // the answers' questions, by ID
	Mistakes  map[int64]Mistake  // the mistakes tagged on those questions' options, by ID
}

// SittingMistakeChange is a mistake's change and the sitting answer that
// caused it.
type SittingMistakeChange struct {
	AnswerID int64
	Change   MistakeChange
}

// SubmitUpdate is what compute decides for a sitting.
type SubmitUpdate struct {
	Correct     map[int64]bool // each scored answer's verdict, by answer ID
	Changes     []SittingMistakeChange
	Release     []int64     // held questions that join the bank
	Debrief     *JobRequest // the debrief job to queue, or nil
	DebriefCard string      // what the chat shows for the debrief job
}

// SubmitSitting submits a sitting atomically. Like ApplyAnswer, it locks the
// sitting, its questions and their tagged mistakes, and calls compute with
// their current state. It then writes each answer's verdict, the mistakes'
// states and their events (linked to the sitting answers), the questions
// released into the bank, submitted_at and timed_out, and the debrief job
// with its chat card. A sitting already submitted returns already=true
// without calling compute, so a second submit changes nothing. Nothing here
// touches a rating or a question's b.
func (s *Store) SubmitSitting(ctx context.Context, id int64, at time.Time, timedOut bool,
	compute func(SubmitState) (SubmitUpdate, error)) (already bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		sit, err := scanSitting(tx.QueryRow(ctx, `SELECT `+sittingCols+` FROM sittings WHERE id = $1 FOR UPDATE`, id))
		if err != nil {
			return notFound(err)
		}
		if sit.SubmittedAt != nil {
			already = true
			return nil
		}
		st := SubmitState{Sitting: sit, Questions: map[int64]Question{}, Mistakes: map[int64]Mistake{}}
		if st.Answers, err = sittingAnswers(ctx, tx, id); err != nil {
			return err
		}
		ids := make([]int64, len(st.Answers))
		for i, a := range st.Answers {
			ids[i] = a.QuestionID
		}
		rows, err := tx.Query(ctx, `SELECT `+questionCols+` FROM questions WHERE id = ANY($1) ORDER BY id FOR UPDATE`, ids)
		if err != nil {
			return err
		}
		var tagged []int64
		for rows.Next() {
			q, err := scanQuestion(rows)
			if err != nil {
				rows.Close()
				return err
			}
			st.Questions[q.ID] = q
			tagged = append(tagged, q.MistakeIDs...)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		ms, err := queryMistakes(ctx, tx, `SELECT `+mistakeCols+` FROM mistakes WHERE id = ANY($1) ORDER BY id FOR UPDATE`, tagged)
		if err != nil {
			return err
		}
		for _, m := range ms {
			st.Mistakes[m.ID] = m
		}

		upd, err := compute(st)
		if err != nil {
			return err
		}
		for _, a := range st.Answers {
			correct, ok := upd.Correct[a.ID]
			if !ok {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE sitting_answers SET correct = $2 WHERE id = $1`, a.ID, correct); err != nil {
				return err
			}
		}
		for _, c := range upd.Changes {
			if err := saveMistakeState(ctx, tx, c.Change.ID, c.Change.State); err != nil {
				return err
			}
			if err := addSittingEvent(ctx, tx, c.Change.ID, c.AnswerID, c.Change.Event, at); err != nil {
				return err
			}
		}
		if len(upd.Release) > 0 {
			if _, err := tx.Exec(ctx, `UPDATE questions SET status = 'active' WHERE id = ANY($1) AND status = 'held'`, upd.Release); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE sittings SET submitted_at = $2, timed_out = $3 WHERE id = $1`, id, at, timedOut); err != nil {
			return err
		}
		if upd.Debrief != nil {
			if _, err := createJob(ctx, tx, upd.DebriefCard, "request", *upd.Debrief); err != nil {
				return err
			}
		}
		return nil
	})
	return already, err
}

// addSittingEvent records a hit or clear that a sitting answer caused.
func addSittingEvent(ctx context.Context, q querier, mistakeID, sittingAnswerID int64, kind mistakes.EventKind, at time.Time) error {
	_, err := q.Exec(ctx, `INSERT INTO mistake_events (mistake_id, sitting_answer_id, kind, happened_at) VALUES ($1, $2, $3, $4)`,
		mistakeID, sittingAnswerID, string(kind), at)
	return err
}

// LatestDebriefJob is the newest debrief job for the sitting, or nil.
func (s *Store) LatestDebriefJob(ctx context.Context, sittingID int64) (*Job, error) {
	return latestDebriefJob(ctx, s.pool, sittingID)
}

func latestDebriefJob(ctx context.Context, q querier, sittingID int64) (*Job, error) {
	j, err := scanJob(q.QueryRow(ctx, `SELECT `+jobCols+` FROM jobs WHERE request->>'kind' = $1
		AND (request->>'sitting_id')::bigint = $2 ORDER BY id DESC LIMIT 1`, JobDebrief, sittingID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}
