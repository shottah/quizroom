-- Exams: an exam inside a topic, its rubric sections, complete papers whose
-- questions are held until sat, sittings and their answers.
CREATE TABLE exams (
  id             BIGSERIAL PRIMARY KEY,
  topic_id       BIGINT NOT NULL REFERENCES topics(id) ON DELETE CASCADE,
  code           TEXT NOT NULL,
  name           TEXT NOT NULL,
  minutes        INT NOT NULL CHECK (minutes > 0),
  pass_mark      INT NOT NULL,
  pass_scale     INT NOT NULL CHECK (pass_scale > 0),
  choose         INT NOT NULL DEFAULT 0 CHECK (choose >= 0),
  difficulty_min INT NOT NULL CHECK (difficulty_min BETWEEN 1 AND 10),
  difficulty_max INT NOT NULL CHECK (difficulty_max BETWEEN 1 AND 10),
  notes          TEXT NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX exams_topic_code ON exams (topic_id, lower(code));

CREATE TABLE exam_sections (
  id        BIGSERIAL PRIMARY KEY,
  exam_id   BIGINT NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
  position  INT NOT NULL,
  name      TEXT NOT NULL,
  questions INT NOT NULL CHECK (questions > 0),
  covers    TEXT NOT NULL DEFAULT '',
  UNIQUE (exam_id, position)
);

CREATE TABLE papers (
  id         BIGSERIAL PRIMARY KEY,
  exam_id    BIGINT NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
  number     INT NOT NULL,
  job_id     BIGINT REFERENCES jobs(id),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (exam_id, number)
);

ALTER TABLE questions
  ADD COLUMN paper_id       BIGINT REFERENCES papers(id),
  ADD COLUMN section_id     BIGINT REFERENCES exam_sections(id),
  ADD COLUMN paper_position INT,
  ADD COLUMN mirrors_id     BIGINT REFERENCES questions(id);
ALTER TABLE questions DROP CONSTRAINT questions_kind_check,
  ADD CONSTRAINT questions_kind_check CHECK (kind IN ('single', 'multi', 'choose'));
ALTER TABLE questions DROP CONSTRAINT questions_status_check,
  ADD CONSTRAINT questions_status_check CHECK (status IN ('active', 'flagged', 'held'));
CREATE UNIQUE INDEX questions_paper_position ON questions (paper_id, paper_position) WHERE paper_id IS NOT NULL;
CREATE INDEX questions_mirrors ON questions (mirrors_id) WHERE mirrors_id IS NOT NULL;

CREATE TABLE sittings (
  id           BIGSERIAL PRIMARY KEY,
  paper_id     BIGINT NOT NULL REFERENCES papers(id) ON DELETE CASCADE,
  started_at   TIMESTAMPTZ NOT NULL,
  deadline     TIMESTAMPTZ NOT NULL,
  submitted_at TIMESTAMPTZ,
  timed_out    BOOLEAN NOT NULL DEFAULT false,
  resit        BOOLEAN NOT NULL DEFAULT false,
  debrief      TEXT NOT NULL DEFAULT '',
  disputes     JSONB NOT NULL DEFAULT '[]'
);
-- One sitting open at a time: every open row has the same indexed value.
CREATE UNIQUE INDEX sittings_one_open ON sittings ((submitted_at IS NULL)) WHERE submitted_at IS NULL;

CREATE TABLE sitting_answers (
  id           BIGSERIAL PRIMARY KEY,
  sitting_id   BIGINT NOT NULL REFERENCES sittings(id) ON DELETE CASCADE,
  position     INT NOT NULL,
  question_id  BIGINT NOT NULL REFERENCES questions(id),
  option_order INT[] NOT NULL,
  chosen       INT[] NOT NULL DEFAULT '{}',
  marked       BOOLEAN NOT NULL DEFAULT false,
  answered_at  TIMESTAMPTZ,
  correct      BOOLEAN,
  UNIQUE (sitting_id, position)
);
CREATE INDEX sitting_answers_question ON sitting_answers (question_id);

ALTER TABLE mistake_events ADD COLUMN sitting_answer_id BIGINT REFERENCES sitting_answers(id) ON DELETE CASCADE;
ALTER TABLE mistakes DROP CONSTRAINT mistakes_source_check,
  ADD CONSTRAINT mistakes_source_check CHECK (source IN ('seed', 'quiz', 'chat', 'mock', 'exam'));
ALTER TABLE quizzes DROP CONSTRAINT quizzes_kind_check,
  ADD CONSTRAINT quizzes_kind_check CHECK (kind IN ('practice', 'check', 'drill')),
  ADD COLUMN sitting_id BIGINT REFERENCES sittings(id),
  ADD COLUMN drill_ids  BIGINT[] NOT NULL DEFAULT '{}';
ALTER TABLE jobs ADD COLUMN progress TEXT NOT NULL DEFAULT '';

-- Each time a question was in front of the learner: shown in a quiz, or in a
-- submitted sitting. The 7-day rest reads this.
CREATE VIEW question_seen AS
  SELECT question_id, shown_at AS seen_at FROM answers
  UNION ALL
  SELECT a.question_id, s.submitted_at FROM sitting_answers a JOIN sittings s ON s.id = a.sitting_id
  WHERE s.submitted_at IS NOT NULL;
