-- Where a looked-up rubric came from. Only the exam setup job writes these;
-- an empty guide_url means the rubric was written in the chat.
ALTER TABLE exams
    ADD COLUMN guide_title   text    NOT NULL DEFAULT '',
    ADD COLUMN guide_url     text    NOT NULL DEFAULT '',
    ADD COLUMN guide_version text    NOT NULL DEFAULT '',
    ADD COLUMN guide_date    text    NOT NULL DEFAULT '',
    ADD COLUMN guide_read_at timestamptz,
    ADD COLUMN guide_changed boolean NOT NULL DEFAULT false;
