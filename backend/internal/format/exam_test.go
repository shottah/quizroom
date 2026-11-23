package format

import (
	"encoding/json"
	"strings"
	"testing"
)

func goodExam() NewExam {
	return NewExam{
		Topic: "docker", Code: "EX-100", Name: "Example Certification",
		Minutes: 130, PassMark: 720, PassScale: 1000, Choose: 10, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario questions.",
		Sections: []NewExamSection{
			{Name: "Section A", Questions: 19, Covers: "Images"},
			{Name: "Section B", Questions: 17, Covers: "Compose"},
		},
	}
}

func examReply(e ...NewExam) Reply { return Reply{NewExams: e} }

func TestValidateExamNew(t *testing.T) {
	c := Validate(examReply(goodExam()), known())
	if c.Exam == nil || c.Exam.Code != "EX-100" || c.ReplaceExam != 0 || len(c.Dropped) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestValidateExamBounds(t *testing.T) {
	long := func(n int) string { return strings.Repeat("x", n) }
	cases := map[string]func(*NewExam){
		"bad code":            func(e *NewExam) { e.Code = "!" },
		"blank name":          func(e *NewExam) { e.Name = " " },
		"long name":           func(e *NewExam) { e.Name = long(MaxExamText + 1) },
		"minutes low":         func(e *NewExam) { e.Minutes = 9 },
		"minutes high":        func(e *NewExam) { e.Minutes = 301 },
		"scale zero":          func(e *NewExam) { e.PassScale = 0 },
		"pass mark zero":      func(e *NewExam) { e.PassMark = 0 },
		"pass mark over":      func(e *NewExam) { e.PassMark = 1001 },
		"no sections":         func(e *NewExam) { e.Sections = nil },
		"too many sections":   func(e *NewExam) { e.Sections = make([]NewExamSection, MaxSections+1) },
		"blank section name":  func(e *NewExam) { e.Sections[0].Name = "" },
		"long section name":   func(e *NewExam) { e.Sections[0].Name = long(MaxExamText + 1) },
		"empty section":       func(e *NewExam) { e.Sections[0].Questions = 0 },
		"blank covers":        func(e *NewExam) { e.Sections[0].Covers = " " },
		"long covers":         func(e *NewExam) { e.Sections[0].Covers = long(MaxCovers + 1) },
		"total below 5":       func(e *NewExam) { e.Sections = []NewExamSection{{Name: "A", Questions: 4, Covers: "x"}}; e.Choose = 0 },
		"total above 100":     func(e *NewExam) { e.Sections[0].Questions = 90 },
		"choose negative":     func(e *NewExam) { e.Choose = -1 },
		"choose over total":   func(e *NewExam) { e.Choose = 37 },
		"difficulty min zero": func(e *NewExam) { e.DifficultyMin = 0 },
		"difficulty max 11":   func(e *NewExam) { e.DifficultyMax = 11 },
		"difficulty inverted": func(e *NewExam) { e.DifficultyMin, e.DifficultyMax = 8, 4 },
		"long notes":          func(e *NewExam) { e.Notes = long(MaxNotes + 1) },
	}
	for name, mutate := range cases {
		e := goodExam()
		mutate(&e)
		c := Validate(examReply(e), known())
		if c.Exam != nil || len(c.Dropped) != 1 || c.Dropped[0].What != "exam: "+e.Code || c.Dropped[0].Reason != ReasonFormat {
			t.Errorf("%s: exam %v, dropped %+v", name, c.Exam, c.Dropped)
		}
	}
}

func TestValidateExamTopicInSameReply(t *testing.T) {
	e := goodExam()
	e.Topic = "terraform"
	c := Validate(examReply(e), known())
	if c.Exam != nil || len(c.Dropped) != 1 || c.Dropped[0].Reason != ReasonUnknown {
		t.Fatalf("%+v", c)
	}
	r := examReply(e)
	r.NewTopics = []NewTopic{{Slug: "terraform", Name: "Terraform", Subtopics: []NewSubtopic{{Slug: "state", Name: "State"}, {Slug: "modules", Name: "Modules"}}}}
	if c := Validate(r, known()); c.Exam == nil || c.Topic == nil || len(c.Dropped) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestValidateExamOnePerReply(t *testing.T) {
	second := goodExam()
	second.Code = "EX-200"
	c := Validate(examReply(goodExam(), second), known())
	if c.Exam == nil || c.Exam.Code != "EX-100" || len(c.Dropped) != 1 || c.Dropped[0].What != "exam: EX-200" || c.Dropped[0].Reason != ReasonOneExam {
		t.Fatalf("%+v", c)
	}
}

func knownWithExam(papers int) Known {
	k := known()
	k.Exams = map[string]map[string]KnownExam{"docker": {"ex-100": {ID: 7, Code: "EX-100", Papers: papers}}}
	return k
}

func TestValidateExamCorrection(t *testing.T) {
	e := goodExam()
	e.Code = "ex-100"
	c := Validate(examReply(e), knownWithExam(0))
	if c.Exam == nil || c.ReplaceExam != 7 || len(c.Dropped) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestValidateExamLocked(t *testing.T) {
	c := Validate(examReply(goodExam()), knownWithExam(1))
	if c.Exam != nil || len(c.Dropped) != 1 || c.Dropped[0].Reason != "EX-100 has papers, so its rubric is locked" {
		t.Fatalf("%+v", c)
	}
}

func TestReplySchemaHasNewExams(t *testing.T) {
	raw, err := ReplySchema()
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	exams, ok := s["properties"].(map[string]any)["new_exams"].(map[string]any)
	if !ok || exams["type"] != "array" {
		t.Fatalf("new_exams = %v, want a non-null array", exams)
	}
}
