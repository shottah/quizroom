package format

import (
	"fmt"
	"regexp"
	"strings"
)

// Limits on an exam's rubric.
const (
	MinMinutes  = 10
	MaxMinutes  = 300
	MaxSections = 10
	MinPaper    = 5
	MaxPaper    = 100
	MaxExamText = 120
	MaxCovers   = 1500
	MaxNotes    = 2000
	MaxAsks     = 500
)

// Reasons an exam is dropped.
const (
	ReasonOneExam    = "only one exam per reply"
	ReasonExamLocked = "%s has papers, so its rubric is locked"

	ReasonLookupTopic = "the exam setup creates this topic from the guide"
)

var codeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{1,29}$`)

// NewExam is an exam's rubric as Claude writes it, to set one up or, until its
// first paper exists, to correct it.
type NewExam struct {
	Topic         string           `json:"topic" jsonschema:"slug of the topic the exam belongs to: an existing topic or the new topic in new_topics"`
	Code          string           `json:"code" jsonschema:"the exam's code from the official exam guide; sending the same code again corrects the exam"`
	Name          string           `json:"name" jsonschema:"the exam's full name, at most 120 characters"`
	Minutes       int              `json:"minutes" jsonschema:"the time limit in minutes, 10-300"`
	PassMark      int              `json:"pass_mark" jsonschema:"the score needed to pass, on the exam's own scale"`
	PassScale     int              `json:"pass_scale" jsonschema:"what the score is out of, for example 1000 or 100"`
	Choose        int              `json:"choose" jsonschema:"how many questions of a paper are multiple response; 0 when none"`
	DifficultyMin int              `json:"difficulty_min" jsonschema:"easiest difficulty on the rubric, 1-10"`
	DifficultyMax int              `json:"difficulty_max" jsonschema:"hardest difficulty on the rubric, 1-10, at least difficulty_min"`
	Notes         string           `json:"notes" jsonschema:"writing notes for papers, at most 2000 characters: question styles, wording and traps; never ask stems to say how many to choose, because the app shows the count; empty when none"`
	Sections      []NewExamSection `json:"sections" jsonschema:"1-10 sections in the guide's order"`
}

// NewExamSection is one section of an exam's rubric.
type NewExamSection struct {
	Name      string `json:"name" jsonschema:"the section's name from the guide, at most 120 characters"`
	Questions int    `json:"questions" jsonschema:"exactly how many questions of a paper come from this section; the sections add up to 5-100"`
	Covers    string `json:"covers" jsonschema:"what the section covers, at most 1500 characters: its objectives and key ideas"`
}

// KnownExam is a stored exam, for checking corrections.
type KnownExam struct {
	ID     int64
	Code   string
	Papers int
}

// checkLookup returns why an exam lookup is dropped, or "" when it is fine,
// and the lookup as it is kept: the code trimmed, with inner runs of spaces
// collapsed to one, before any check; TopicName cleared for an existing topic
// and, for a new one, taken from newTopics when the lookup leaves it blank.
func checkLookup(l ExamLookup, newTopics []NewTopic, k Known) (string, ExamLookup) {
	l.Code = strings.Join(strings.Fields(l.Code), " ")
	if !codeRe.MatchString(l.Code) || tooLong(l.Asks, MaxAsks) {
		return ReasonFormat, l
	}
	if _, exists := k.Subtopics[l.Topic]; exists {
		l.TopicName = ""
	} else {
		if !slugRe.MatchString(l.Topic) {
			return ReasonFormat, l
		}
		if blank(l.TopicName) {
			for _, t := range newTopics {
				if t.Slug == l.Topic {
					l.TopicName = t.Name
				}
			}
		}
		if blank(l.TopicName) || tooLong(l.TopicName, MaxExamText) {
			return ReasonFormat, l
		}
	}
	if existing, ok := k.Exams[l.Topic][strings.ToLower(l.Code)]; ok && existing.Papers > 0 {
		return fmt.Sprintf(ReasonExamLocked, existing.Code), l
	}
	return "", l
}

// checkExam returns why an exam is dropped, or "" when it is fine, the ID of
// the stored exam it replaces (0 for a new exam), and whether the reason is
// that exam's lock.
func checkExam(e NewExam, subtopics map[string]map[string]bool, k Known) (string, int64, bool) {
	if _, ok := subtopics[e.Topic]; !ok {
		return ReasonUnknown, 0, false
	}
	if !codeRe.MatchString(e.Code) || blank(e.Name) || tooLong(e.Name, MaxExamText) ||
		e.Minutes < MinMinutes || e.Minutes > MaxMinutes ||
		e.PassScale < 1 || e.PassMark < 1 || e.PassMark > e.PassScale ||
		len(e.Sections) < 1 || len(e.Sections) > MaxSections ||
		e.DifficultyMin < 1 || e.DifficultyMax > 10 || e.DifficultyMin > e.DifficultyMax ||
		tooLong(e.Notes, MaxNotes) {
		return ReasonFormat, 0, false
	}
	total := 0
	for _, s := range e.Sections {
		if blank(s.Name) || tooLong(s.Name, MaxExamText) || s.Questions < 1 || blank(s.Covers) || tooLong(s.Covers, MaxCovers) {
			return ReasonFormat, 0, false
		}
		total += s.Questions
	}
	if total < MinPaper || total > MaxPaper || e.Choose < 0 || e.Choose > total {
		return ReasonFormat, 0, false
	}
	if existing, ok := k.Exams[e.Topic][strings.ToLower(e.Code)]; ok {
		if existing.Papers > 0 {
			return fmt.Sprintf(ReasonExamLocked, existing.Code), 0, true
		}
		return "", existing.ID, false
	}
	return "", 0, false
}
