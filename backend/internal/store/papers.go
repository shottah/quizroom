package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"quizroom/internal/format"
	"quizroom/internal/rating"
)

// ErrDuplicateStem is a paper question whose stem is already stored in the
// exam's topic. The whole paper is refused.
var ErrDuplicateStem = errors.New("a question in the paper repeats one already stored, so no paper was stored. Press Retry.")

// stemKeyUnique is the constraint that keeps a topic's stems unique.
const stemKeyUnique = "questions_topic_id_stem_key_key"

// Paper is one complete paper of an exam.
type Paper struct {
	ID        int64     `json:"id"`
	ExamID    int64     `json:"exam_id"`
	Number    int       `json:"number"`
	CreatedAt time.Time `json:"created_at"`
}

// PaperQuestion is a checked question with its place in a paper: its rubric
// section and its position, from 1.
type PaperQuestion struct {
	SectionID int64
	Position  int
	Question  format.Question
}

// StorePaper stores a whole paper in one transaction. It locks the exam row,
// numbers the paper one more than the exam's highest so far, and inserts every
// question as held, with its paper, section and position. Tags resolve as in
// ApplyReply. A stem already stored in the topic fails the whole paper with
// ErrDuplicateStem. Unlike ApplyReply it leaves needs_questions alone: a held
// question can't serve practice until its paper is sat.
func (s *Store) StorePaper(ctx context.Context, examID, jobID int64, qs []PaperQuestion, at time.Time) (number int, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var topicID int64
		var topicSlug string
		if err := tx.QueryRow(ctx, `SELECT e.topic_id, t.slug FROM exams e JOIN topics t ON t.id = e.topic_id
			WHERE e.id = $1 FOR UPDATE OF e`, examID).Scan(&topicID, &topicSlug); err != nil {
			return notFound(err)
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(number), 0) + 1 FROM papers WHERE exam_id = $1`, examID).Scan(&number); err != nil {
			return err
		}
		var job *int64
		if jobID != 0 {
			job = &jobID
		}
		var paperID int64
		if err := tx.QueryRow(ctx, `INSERT INTO papers (exam_id, number, job_id, created_at) VALUES ($1, $2, $3, $4) RETURNING id`,
			examID, number, job, at).Scan(&paperID); err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `SELECT slug, id FROM subtopics WHERE topic_id = $1`, topicID)
		if err != nil {
			return err
		}
		subtopics := map[string]int64{}
		for rows.Next() {
			var slug string
			var id int64
			if err := rows.Scan(&slug, &id); err != nil {
				rows.Close()
				return err
			}
			subtopics[slug] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, pq := range qs {
			q := pq.Question
			sub, ok := subtopics[q.Subtopic]
			if q.Topic != topicSlug || !ok {
				return fmt.Errorf("paper question %q: %s", head(q.Stem, 60), format.ReasonUnknown)
			}
			opts, tags := resolveTags(q.Options, nil)
			_, err := tx.Exec(ctx, `INSERT INTO questions (topic_id, subtopic_id, kind, stem, stem_key, code, code_lang, difficulty, b,
					status, options, mistake_ids, job_id, created_at, paper_id, section_id, paper_position)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'held', $10, $11, $12, $13, $14, $15, $16)`,
				topicID, sub, string(q.Kind), q.Stem, format.StemKey(q.Stem), q.Code, q.CodeLang, q.Difficulty,
				rating.BFromDifficulty(q.Difficulty), opts, tags, job, at, paperID, pq.SectionID, pq.Position)
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == stemKeyUnique {
				return ErrDuplicateStem
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return number, nil
}

// Paper returns one paper, or ErrNotFound.
func (s *Store) Paper(ctx context.Context, id int64) (Paper, error) {
	var p Paper
	err := s.pool.QueryRow(ctx, `SELECT id, exam_id, number, created_at FROM papers WHERE id = $1`, id).Scan(&p.ID, &p.ExamID, &p.Number, &p.CreatedAt)
	return p, notFound(err)
}

// ExamPapers lists an exam's papers by number.
func (s *Store) ExamPapers(ctx context.Context, examID int64) ([]Paper, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, exam_id, number, created_at FROM papers WHERE exam_id = $1 ORDER BY number`, examID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Paper{}
	for rows.Next() {
		var p Paper
		if err := rows.Scan(&p.ID, &p.ExamID, &p.Number, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PaperQuestions are a paper's questions by position, whatever their status.
func (s *Store) PaperQuestions(ctx context.Context, paperID int64) ([]Question, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+questionCols+` FROM questions WHERE paper_id = $1 ORDER BY paper_position`, paperID)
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

// PaperStems are the stems of an exam's papers, newest paper first, each
// paper in position order.
func (s *Store) PaperStems(ctx context.Context, examID int64, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT q.stem FROM questions q JOIN papers p ON p.id = q.paper_id
		WHERE p.exam_id = $1 ORDER BY p.number DESC, q.paper_position LIMIT $2`, examID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var stem string
		if err := rows.Scan(&stem); err != nil {
			return nil, err
		}
		out = append(out, stem)
	}
	return out, rows.Err()
}
