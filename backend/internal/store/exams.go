package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"quizroom/internal/format"
)

// Exam is an exam's rubric: what a paper of it looks like.
type Exam struct {
	ID            int64         `json:"id"`
	TopicID       int64         `json:"topic_id"`
	Code          string        `json:"code"`
	Name          string        `json:"name"`
	Minutes       int           `json:"minutes"`
	PassMark      int           `json:"pass_mark"`
	PassScale     int           `json:"pass_scale"`
	Choose        int           `json:"choose"`
	DifficultyMin int           `json:"difficulty_min"`
	DifficultyMax int           `json:"difficulty_max"`
	Notes         string        `json:"notes"`
	Sections      []ExamSection `json:"sections"`
	CreatedAt     time.Time     `json:"created_at"`
}

// ExamSection is one section of an exam's rubric.
type ExamSection struct {
	ID        int64  `json:"id"`
	Position  int    `json:"position"`
	Name      string `json:"name"`
	Questions int    `json:"questions"`
	Covers    string `json:"covers"`
}

const examCols = `id, topic_id, code, name, minutes, pass_mark, pass_scale, choose, difficulty_min, difficulty_max, notes, created_at`

func scanExam(row interface{ Scan(...any) error }) (Exam, error) {
	var e Exam
	err := row.Scan(&e.ID, &e.TopicID, &e.Code, &e.Name, &e.Minutes, &e.PassMark, &e.PassScale, &e.Choose,
		&e.DifficultyMin, &e.DifficultyMax, &e.Notes, &e.CreatedAt)
	e.Sections = []ExamSection{}
	return e, err
}

// loadSections fills in the sections of the given exams, in position order.
func (s *Store) loadSections(ctx context.Context, exams []Exam) error {
	if len(exams) == 0 {
		return nil
	}
	ids := make([]int64, len(exams))
	at := map[int64]int{}
	for i, e := range exams {
		ids[i], at[e.ID] = e.ID, i
	}
	rows, err := s.pool.Query(ctx, `SELECT id, exam_id, position, name, questions, covers FROM exam_sections
		WHERE exam_id = ANY($1) ORDER BY exam_id, position`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sec ExamSection
		var examID int64
		if err := rows.Scan(&sec.ID, &examID, &sec.Position, &sec.Name, &sec.Questions, &sec.Covers); err != nil {
			return err
		}
		exams[at[examID]].Sections = append(exams[at[examID]].Sections, sec)
	}
	return rows.Err()
}

// Exam returns one exam with its sections by position, or ErrNotFound.
func (s *Store) Exam(ctx context.Context, id int64) (Exam, error) {
	e, err := scanExam(s.pool.QueryRow(ctx, `SELECT `+examCols+` FROM exams WHERE id = $1`, id))
	if err != nil {
		return e, notFound(err)
	}
	list := []Exam{e}
	if err := s.loadSections(ctx, list); err != nil {
		return e, err
	}
	return list[0], nil
}

// TopicExams lists a topic's exams, oldest first, with their sections.
func (s *Store) TopicExams(ctx context.Context, topicID int64) ([]Exam, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+examCols+` FROM exams WHERE topic_id = $1 ORDER BY id`, topicID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Exam
	for rows.Next() {
		e, err := scanExam(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, s.loadSections(ctx, out)
}

// PaperCount is how many papers an exam has.
func (s *Store) PaperCount(ctx context.Context, examID int64) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM papers WHERE exam_id = $1`, examID).Scan(&n)
	return n, err
}

// knownExams is the exams of every topic, for checking corrections.
func (s *Store) knownExams(ctx context.Context) (map[string]map[string]format.KnownExam, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.slug, e.id, e.code, (SELECT count(*) FROM papers p WHERE p.exam_id = e.id)
		FROM exams e JOIN topics t ON t.id = e.topic_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]format.KnownExam{}
	for rows.Next() {
		var topic string
		var e format.KnownExam
		if err := rows.Scan(&topic, &e.ID, &e.Code, &e.Papers); err != nil {
			return nil, err
		}
		if out[topic] == nil {
			out[topic] = map[string]format.KnownExam{}
		}
		out[topic][strings.ToLower(e.Code)] = e
	}
	return out, rows.Err()
}

// applyExam stores a checked exam inside ApplyReply's transaction: a new exam,
// or a replacement of the rubric of exam `replace` (0 for new). A replacement
// locks the exam row and re-checks for papers; if one has been written since
// the reply was checked, the exam is dropped. Subtopics are never touched.
func applyExam(ctx context.Context, tx pgx.Tx, e format.NewExam, replace int64) (*format.Dropped, error) {
	var id int64
	if replace == 0 {
		var topicID int64
		if err := tx.QueryRow(ctx, `SELECT id FROM topics WHERE slug = $1`, e.Topic).Scan(&topicID); err != nil {
			return nil, err
		}
		if err := tx.QueryRow(ctx, `INSERT INTO exams (topic_id, code, name, minutes, pass_mark, pass_scale, choose, difficulty_min, difficulty_max, notes)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
			topicID, e.Code, e.Name, e.Minutes, e.PassMark, e.PassScale, e.Choose, e.DifficultyMin, e.DifficultyMax, e.Notes).Scan(&id); err != nil {
			return nil, err
		}
	} else {
		var stored string
		if err := tx.QueryRow(ctx, `SELECT code FROM exams WHERE id = $1 FOR UPDATE`, replace).Scan(&stored); err != nil {
			return nil, err
		}
		var papers int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM papers WHERE exam_id = $1`, replace).Scan(&papers); err != nil {
			return nil, err
		}
		if papers > 0 {
			return &format.Dropped{What: "exam: " + e.Code, Reason: fmt.Sprintf(format.ReasonExamLocked, stored)}, nil
		}
		id = replace
		if _, err := tx.Exec(ctx, `UPDATE exams SET code = $2, name = $3, minutes = $4, pass_mark = $5, pass_scale = $6, choose = $7,
			difficulty_min = $8, difficulty_max = $9, notes = $10 WHERE id = $1`,
			id, e.Code, e.Name, e.Minutes, e.PassMark, e.PassScale, e.Choose, e.DifficultyMin, e.DifficultyMax, e.Notes); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM exam_sections WHERE exam_id = $1`, id); err != nil {
			return nil, err
		}
	}
	for i, sec := range e.Sections {
		if _, err := tx.Exec(ctx, `INSERT INTO exam_sections (exam_id, position, name, questions, covers) VALUES ($1, $2, $3, $4, $5)`,
			id, i, sec.Name, sec.Questions, sec.Covers); err != nil {
			return nil, err
		}
	}
	return nil, nil
}
