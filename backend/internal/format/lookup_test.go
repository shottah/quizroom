package format

import (
	"reflect"
	"strings"
	"testing"
)

func lookupReply(ls ...ExamLookup) Reply { return Reply{ExamLookups: ls} }

func TestValidateLookupExistingTopic(t *testing.T) {
	c := Validate(lookupReply(ExamLookup{Code: "SAA-C03", Topic: "docker", TopicName: "ignored", Asks: "difficulty 6–9"}), known())
	want := &ExamLookup{Code: "SAA-C03", Topic: "docker", Asks: "difficulty 6–9"}
	if !reflect.DeepEqual(c.Lookup, want) || len(c.Dropped) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestValidateLookupNewTopic(t *testing.T) {
	l := ExamLookup{Code: "SAA-C03", Topic: "aws-saa", TopicName: "AWS Solutions Architect Associate"}
	c := Validate(lookupReply(l), known())
	if !reflect.DeepEqual(c.Lookup, &l) || len(c.Dropped) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestValidateLookupBad(t *testing.T) {
	base := ExamLookup{Code: "SAA-C03", Topic: "aws-saa", TopicName: "AWS SAA"}
	cases := map[string]func(l *ExamLookup){
		"code":      func(l *ExamLookup) { l.Code = "!" },
		"blank":     func(l *ExamLookup) { l.TopicName = " " },
		"slug":      func(l *ExamLookup) { l.Topic = "AWS SAA" },
		"long asks": func(l *ExamLookup) { l.Asks = strings.Repeat("a", MaxAsks+1) },
		"long name": func(l *ExamLookup) { l.TopicName = strings.Repeat("a", MaxExamText+1) },
	}
	for name, change := range cases {
		l := base
		change(&l)
		c := Validate(lookupReply(l), known())
		if c.Lookup != nil || len(c.Dropped) != 1 || c.Dropped[0].Reason != ReasonFormat {
			t.Errorf("%s: %+v", name, c)
		}
	}
}

func TestValidateLookupLockedIgnoresCase(t *testing.T) {
	c := Validate(lookupReply(ExamLookup{Code: "Ex-100", Topic: "docker"}), knownWithExam(1))
	want := Dropped{"exam lookup: Ex-100", "EX-100 has papers, so its rubric is locked"}
	if c.Lookup != nil || !reflect.DeepEqual(c.Dropped, []Dropped{want}) {
		t.Fatalf("%+v", c)
	}
}

// The code is trimmed, with inner runs of spaces collapsed, before any check,
// so stray spacing can't slip past the lock.
func TestValidateLookupCodeSpacing(t *testing.T) {
	k := known()
	k.Exams = map[string]map[string]KnownExam{"docker": {"saa-c03": {ID: 7, Code: "SAA-C03", Papers: 1}}}
	c := Validate(lookupReply(ExamLookup{Code: "SAA-C03 ", Topic: "docker"}), k)
	if c.Lookup != nil || len(c.Dropped) != 1 || c.Dropped[0].Reason != "SAA-C03 has papers, so its rubric is locked" {
		t.Fatalf("%+v", c)
	}
	c = Validate(lookupReply(ExamLookup{Code: "  SAA  \t C03 ", Topic: "docker"}), known())
	if c.Lookup == nil || c.Lookup.Code != "SAA C03" || len(c.Dropped) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestValidateLookupOneExamPerReply(t *testing.T) {
	c := Validate(lookupReply(
		ExamLookup{Code: "SAA-C03", Topic: "docker"},
		ExamLookup{Code: "AZ-104", Topic: "docker"},
	), known())
	if c.Lookup == nil || c.Lookup.Code != "SAA-C03" ||
		!reflect.DeepEqual(c.Dropped, []Dropped{{"exam lookup: AZ-104", ReasonOneExam}}) {
		t.Fatalf("%+v", c)
	}

	r := lookupReply(ExamLookup{Code: "SAA-C03", Topic: "docker"})
	r.NewExams = []NewExam{goodExam()}
	c = Validate(r, known())
	if c.Exam == nil || c.Lookup != nil ||
		!reflect.DeepEqual(c.Dropped, []Dropped{{"exam lookup: SAA-C03", ReasonOneExam}}) {
		t.Fatalf("%+v", c)
	}
}

func TestValidateLookupDropsChatTopic(t *testing.T) {
	q := good("A stem?")
	q.Topic, q.Subtopic = "aws-saa", "a"
	q.Options = append([]Option(nil), q.Options...)
	q.Options[1].Mistake = "n1"
	r := lookupReply(ExamLookup{Code: "SAA-C03", Topic: "aws-saa"})
	r.NewTopics = []NewTopic{{Slug: "aws-saa", Name: "AWS SAA", Subtopics: []NewSubtopic{{"a", "A"}, {"b", "B"}}}}
	r.Questions = []Question{q}
	r.NewMistakes = []NewMistake{{Key: "n1", Topic: "aws-saa", Subtopic: "a", Belief: "x", Correction: "y"}}
	c := Validate(r, known())
	if c.Topic != nil || c.Lookup == nil || c.Lookup.TopicName != "AWS SAA" ||
		len(c.Questions) != 0 || len(c.Mistakes) != 0 || len(c.Dropped) != 3 {
		t.Fatalf("%+v", c)
	}
	for _, d := range c.Dropped {
		if d.Reason != ReasonLookupTopic {
			t.Errorf("%+v", d)
		}
	}
}
