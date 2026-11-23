package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/format"
	"quizroom/internal/mistakes"
	"quizroom/internal/rating"
)

// ErrDebriefStored is a debrief of a sitting that already has its debrief
// text. A sitting has one debrief.
var ErrDebriefStored = errors.New("this sitting already has its debrief")

// DebriefMistake is a new mistake from a sitting's debrief and the miss it
// explains: that sitting answer, and its question's subtopic. Key is unique
// across the whole debrief, so look-alikes from any of its calls can be
// tagged with it.
type DebriefMistake struct {
	Key                  string
	AnswerID, SubtopicID int64
	Belief, Correction   string
}

// DebriefLookAlike is a checked look-alike question, the paper question it
// mirrors, and that question's subtopic.
type DebriefLookAlike struct {
	MirrorsID, SubtopicID int64
	Question              format.Question
}

// ApplyDebrief stores a submitted sitting's whole debrief in one transaction.
// A sitting has one debrief: one that already has its debrief text gets
// ErrDebriefStored and nothing is stored, and the sitting's lock makes a
// second debrief wait for the first and then see its text. First it locks the
// misses' questions against a flag: a look-alike or mistake whose miss is
// flagged by then is dropped, so neither it nor its hit is stored, and a flag
// that comes after finds the look-alikes stored here. Then it locks the
// existing mistakes it will change, in ID order (see lockMistakes).
// Each mistake is inserted with source exam; a belief already in the topic
// (case-insensitive) is reused instead. Each gets a hit linked to the sitting
// answer it explains, at the sitting's submitted_at, once per mistake and
// answer, and is replayed, so a new one ends up active and an existing one
// keeps its events in time order. The look-alikes are inserted active in the
// topic, with mirrors_id and job_id, their tags resolved as in ApplyReply
// against m<id> and the mistakes' keys; one whose stem is already stored is
// dropped as a duplicate. Last, the debrief text and the disputes, all of
// them, are written on the sitting. at is when the mistakes and look-alikes
// are created.
func (s *Store) ApplyDebrief(ctx context.Context, sittingID, jobID int64, text string, ms []DebriefMistake, las []DebriefLookAlike,
	disputes []Dispute, at time.Time) (added []Question, dropped []format.Dropped, err error) {
	if disputes == nil {
		disputes = []Dispute{}
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		added, dropped = nil, nil
		var submitted *time.Time
		var topicID int64
		var stored string
		if err := tx.QueryRow(ctx, `SELECT s.submitted_at, s.debrief, e.topic_id FROM sittings s
			JOIN papers p ON p.id = s.paper_id JOIN exams e ON e.id = p.exam_id
			WHERE s.id = $1 FOR UPDATE OF s`, sittingID).Scan(&submitted, &stored, &topicID); err != nil {
			return notFound(err)
		}
		if submitted == nil {
			return fmt.Errorf("sitting %d hasn't been submitted, so it can't be debriefed", sittingID)
		}
		if stored != "" {
			return ErrDebriefStored
		}
		flaggedAnswer, flaggedQuestion, err := lockMisses(ctx, tx, sittingID, ms, las)
		if err != nil {
			return err
		}
		if err := lockMistakes(ctx, tx, topicID, ms, las, flaggedAnswer, flaggedQuestion); err != nil {
			return err
		}

		newIDs := map[string]int64{}
		for _, m := range ms {
			if flaggedAnswer[m.AnswerID] {
				dropped = append(dropped, format.Dropped{What: "mistake: " + head(m.Belief, 60), Reason: format.ReasonVoided})
				continue
			}
			id, err := examMistake(ctx, tx, topicID, m, at)
			if err != nil {
				return err
			}
			newIDs[m.Key] = id
			var hit bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM mistake_events
				WHERE mistake_id = $1 AND sitting_answer_id = $2 AND kind = $3)`, id, m.AnswerID, string(mistakes.HitEvent)).Scan(&hit); err != nil {
				return err
			}
			if hit {
				continue // this miss already counted against the mistake
			}
			if err := addSittingEvent(ctx, tx, id, m.AnswerID, mistakes.HitEvent, *submitted); err != nil {
				return err
			}
			if err := replayMistake(ctx, tx, id); err != nil {
				return err
			}
		}

		var job *int64
		if jobID != 0 {
			job = &jobID
		}
		for _, la := range las {
			q := la.Question
			if flaggedQuestion[la.MirrorsID] {
				dropped = append(dropped, format.Dropped{What: "question: " + head(q.Stem, 60), Reason: format.ReasonVoided})
				continue
			}
			opts, tags := resolveTags(q.Options, newIDs)
			row := tx.QueryRow(ctx, `INSERT INTO questions (topic_id, subtopic_id, kind, stem, stem_key, code, code_lang, difficulty, b,
					options, mistake_ids, job_id, created_at, mirrors_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
				ON CONFLICT (topic_id, stem_key) DO NOTHING RETURNING `+questionCols,
				topicID, la.SubtopicID, string(q.Kind), q.Stem, format.StemKey(q.Stem), q.Code, q.CodeLang, q.Difficulty,
				rating.BFromDifficulty(q.Difficulty), opts, tags, job, at, la.MirrorsID)
			stored, err := scanQuestion(row)
			if errors.Is(err, pgx.ErrNoRows) {
				dropped = append(dropped, format.Dropped{What: "question: " + head(q.Stem, 60), Reason: format.ReasonDuplicate})
				continue
			}
			if err != nil {
				return err
			}
			added = append(added, stored)
		}
		// Look-alikes are active, so they can serve their mistakes' slots.
		var tagged []int64
		for _, q := range added {
			tagged = append(tagged, q.MistakeIDs...)
		}
		if len(tagged) > 0 {
			if _, err := tx.Exec(ctx, `UPDATE mistakes SET needs_questions = false WHERE id = ANY($1)`, tagged); err != nil {
				return err
			}
		}

		_, err = tx.Exec(ctx, `UPDATE sittings SET debrief = $2, disputes = $3 WHERE id = $1`, sittingID, text, disputes)
		return err
	})
	return added, dropped, err
}

// examMistake inserts a debrief's mistake as a new exam mistake in the topic,
// watching until its hit, or returns the ID of the topic's mistake with the
// same belief.
func examMistake(ctx context.Context, tx pgx.Tx, topicID int64, m DebriefMistake, at time.Time) (int64, error) {
	st := mistakes.Initial(mistakes.Exam, at)
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO mistakes (topic_id, subtopic_id, belief, correction, source, status, stage, due_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (topic_id, lower(belief)) DO NOTHING RETURNING id`,
		topicID, m.SubtopicID, m.Belief, m.Correction, string(mistakes.Exam), string(st.Status), st.Stage, dueOf(st), at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT id FROM mistakes WHERE topic_id = $1 AND lower(belief) = lower($2) FOR UPDATE`, topicID, m.Belief).Scan(&id)
	}
	return id, err
}

// lockMisses locks the questions of the misses that ms and las are for, FOR
// SHARE and in ID order as a submit locks them, so a flag of one of them
// waits for this transaction, or this one for the flag. It returns which are
// flagged, by sitting answer and by question.
func lockMisses(ctx context.Context, tx pgx.Tx, sittingID int64, ms []DebriefMistake, las []DebriefLookAlike) (byAnswer, byQuestion map[int64]bool, err error) {
	answers := make([]int64, 0, len(ms))
	for _, m := range ms {
		answers = append(answers, m.AnswerID)
	}
	questions := make([]int64, 0, len(las))
	for _, la := range las {
		questions = append(questions, la.MirrorsID)
	}
	rows, err := tx.Query(ctx, `SELECT a.id, q.id, q.status = 'flagged' FROM sitting_answers a JOIN questions q ON q.id = a.question_id
		WHERE a.sitting_id = $1 AND (a.id = ANY($2) OR q.id = ANY($3)) ORDER BY q.id FOR SHARE OF q`, sittingID, answers, questions)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	byAnswer, byQuestion = map[int64]bool{}, map[int64]bool{}
	for rows.Next() {
		var answerID, questionID int64
		var flagged bool
		if err := rows.Scan(&answerID, &questionID, &flagged); err != nil {
			return nil, nil, err
		}
		byAnswer[answerID], byQuestion[questionID] = flagged, flagged
	}
	return byAnswer, byQuestion, rows.Err()
}

// lockMistakes locks the existing mistakes a debrief will change, FOR UPDATE
// and in ID order as an answer, a submit and a flag lock them, so a flag that
// replays some of them waits for this transaction, or this one for the flag,
// and neither deadlocks: the topic's mistakes that the misses' new mistakes
// reuse by belief (case-insensitive), and the ones the look-alikes are tagged
// with by m<id>. What's flagged is left out, as nothing is stored for it.
func lockMistakes(ctx context.Context, tx pgx.Tx, topicID int64, ms []DebriefMistake, las []DebriefLookAlike,
	flaggedAnswer, flaggedQuestion map[int64]bool) error {
	beliefs := []string{}
	for _, m := range ms {
		if !flaggedAnswer[m.AnswerID] {
			beliefs = append(beliefs, m.Belief)
		}
	}
	tagged := []int64{}
	for _, la := range las {
		if !flaggedQuestion[la.MirrorsID] {
			_, tags := resolveTags(la.Question.Options, nil) // new mistakes' keys resolve to nothing yet
			tagged = append(tagged, tags...)
		}
	}
	if len(beliefs) == 0 && len(tagged) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT id FROM mistakes
		WHERE (topic_id = $1 AND lower(belief) IN (SELECT lower(b) FROM unnest($2::text[]) b)) OR id = ANY($3)
		ORDER BY id FOR UPDATE`, topicID, beliefs, tagged)
	return err
}

// SittingLookAlikes are the active look-alikes that the sitting's debrief
// jobs wrote, in the order of the questions they mirror in the sitting.
func (s *Store) SittingLookAlikes(ctx context.Context, sittingID int64) ([]Question, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+questionCols+` FROM questions
		WHERE status = 'active' AND mirrors_id IS NOT NULL
		  AND job_id IN (SELECT id FROM jobs WHERE request->>'kind' = $2 AND (request->>'sitting_id')::bigint = $1)
		ORDER BY (SELECT a.position FROM sitting_answers a WHERE a.sitting_id = $1 AND a.question_id = questions.mirrors_id), id`,
		sittingID, JobDebrief)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Question{}
	for rows.Next() {
		q, err := scanQuestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}
