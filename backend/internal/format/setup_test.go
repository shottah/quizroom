package format

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const guideText = "# Example Associate (EX-100)\nVersion 1.1\nOctober 29, 2026\n## Domain 1: Secure design (53%)\n## Domain 2: Resilient design (47%)"

func goodSetup() SetupReply {
	return SetupReply{
		NewExams:  []NewExam{goodExam()},
		GuideLine: "Example Associate (EX-100)",
		Version:   "1.1",
		Date:      "October 29, 2026",
		Chosen:    []string{"10 multiple-response questions"},
	}
}

func ask() SetupAsk {
	return SetupAsk{Code: "EX-100", Topic: "docker", Text: guideText, Title: "Example Associate (EX-100)", URL: "https://docs.example.com/ex-100/ex-100.html"}
}

func TestValidateSetupStores(t *testing.T) {
	sc, reason := ValidateSetup(goodSetup(), ask(), known())
	want := &Source{Title: "Example Associate (EX-100)", URL: "https://docs.example.com/ex-100/ex-100.html", Version: "1.1", Date: "October 29, 2026"}
	if reason != "" || sc.Clean.Exam == nil || !reflect.DeepEqual(sc.Clean.Source, want) || sc.Renamed || sc.Clean.Topic != nil {
		t.Fatalf("%q %+v", reason, sc)
	}
}

func newTopicSetup() (SetupReply, SetupAsk) {
	r := goodSetup()
	r.NewExams[0].Topic = "aws-saa"
	r.NewTopics = []NewTopic{{Slug: "aws-saa", Name: "Other", Description: "d", Subtopics: []NewSubtopic{
		{Slug: "sub-a", Name: "A"}, {Slug: "sub-b", Name: "B"}, {Slug: "sub-c", Name: "C"}, {Slug: "sub-d", Name: "D"}, {Slug: "sub-e", Name: "E"},
	}}}
	a := ask()
	a.Topic = "aws-saa"
	a.TopicName = "AWS SAA"
	return r, a
}

func TestValidateSetupCases(t *testing.T) {
	runes := func(n int) string { return strings.Repeat("x", n) }
	cases := []struct {
		name string
		edit func(r *SetupReply, a *SetupAsk, k *Known)
		want string
		then func(t *testing.T, sc SetupClean)
	}{
		{"line normalised", func(r *SetupReply, a *SetupAsk, k *Known) {
			r.GuideLine = "Example Associate – (EX‑100)"
			a.Text = "Example Associate - (EX-100)"
		}, "", nil},
		{"line missing", func(r *SetupReply, a *SetupAsk, k *Known) { r.GuideLine = "Example Professional (EX-200)" }, ReasonGuideLine, nil},
		{"line too long", func(r *SetupReply, a *SetupAsk, k *Known) { r.GuideLine = runes(301) }, ReasonFormat, nil},
		{"line blank", func(r *SetupReply, a *SetupAsk, k *Known) { r.GuideLine = "  " }, ReasonFormat, nil},
		{"code not in line", func(r *SetupReply, a *SetupAsk, k *Known) { r.NewExams[0].Code = "EX-200" }, ReasonGuideCode, nil},
		{"code in other case", func(r *SetupReply, a *SetupAsk, k *Known) { r.NewExams[0].Code = "ex-100" }, "", func(t *testing.T, sc SetupClean) {
			if sc.Renamed {
				t.Fatal("Renamed")
			}
		}},
		{"renamed", func(r *SetupReply, a *SetupAsk, k *Known) {
			a.Text = strings.ReplaceAll(guideText, "EX-100", "EX-101")
			r.GuideLine = "Example Associate (EX-101)"
			r.NewExams[0].Code = "EX-101"
		}, "", func(t *testing.T, sc SetupClean) {
			if !sc.Renamed {
				t.Fatal("not Renamed")
			}
		}},
		{"version not in text", func(r *SetupReply, a *SetupAsk, k *Known) { r.Version = "2.0" }, "", func(t *testing.T, sc SetupClean) {
			if sc.Clean.Source.Version != "" {
				t.Fatalf("%+v", sc.Clean.Source)
			}
		}},
		{"date too long", func(r *SetupReply, a *SetupAsk, k *Known) {
			r.Date = runes(121)
			a.Text += "\n" + r.Date
		}, "", func(t *testing.T, sc SetupClean) {
			if sc.Clean.Source.Date != "" {
				t.Fatalf("%+v", sc.Clean.Source)
			}
		}},
		{"not it", func(r *SetupReply, a *SetupAsk, k *Known) { r.NewExams = []NewExam{} }, "", func(t *testing.T, sc SetupClean) {
			if sc.Clean.Exam != nil {
				t.Fatal("exam")
			}
		}},
		{"wrong topic", func(r *SetupReply, a *SetupAsk, k *Known) { r.NewExams[0].Topic = "kubernetes" }, ReasonSetupTopic, nil},
		{"new topic", func(r *SetupReply, a *SetupAsk, k *Known) { *r, *a = newTopicSetup() }, "", func(t *testing.T, sc SetupClean) {
			if sc.Clean.Topic == nil || sc.Clean.Topic.Name != "AWS SAA" {
				t.Fatalf("%+v", sc.Clean.Topic)
			}
		}},
		{"new topic missing", func(r *SetupReply, a *SetupAsk, k *Known) { *r, *a = newTopicSetup(); r.NewTopics = nil }, ReasonSetupTopic, nil},
		{"new topic wrong slug", func(r *SetupReply, a *SetupAsk, k *Known) { *r, *a = newTopicSetup(); r.NewTopics[0].Slug = "other" }, ReasonSetupTopic, nil},
		{"new topic one subtopic", func(r *SetupReply, a *SetupAsk, k *Known) {
			*r, *a = newTopicSetup()
			r.NewTopics[0].Subtopics = r.NewTopics[0].Subtopics[:1]
		}, ReasonFormat, nil},
		{"existing topic, extra new topic", func(r *SetupReply, a *SetupAsk, k *Known) {
			r.NewTopics = []NewTopic{{Slug: "x", Name: "X"}}
		}, "", func(t *testing.T, sc SetupClean) {
			if sc.Clean.Topic != nil {
				t.Fatal("topic")
			}
		}},
		{"replaces unlocked", func(r *SetupReply, a *SetupAsk, k *Known) { *k = knownWithExam(0) }, "", func(t *testing.T, sc SetupClean) {
			if sc.Clean.ReplaceExam != 7 {
				t.Fatalf("%d", sc.Clean.ReplaceExam)
			}
		}},
		{"locked", func(r *SetupReply, a *SetupAsk, k *Known) { *k = knownWithExam(1) }, "EX-100 has papers, so its rubric is locked", nil},
		{"renamed and locked", func(r *SetupReply, a *SetupAsk, k *Known) { *k = knownWithExam(1); a.Code = "EX-099" }, "EX-100 has papers, so its rubric is locked", nil},
		// A locked code counts only once it's proven to be the guide's.
		{"locked, code not in the guide's line", func(r *SetupReply, a *SetupAsk, k *Known) {
			*k = knownWithExam(1)
			a.Text = strings.ReplaceAll(guideText, "EX-100", "EX-099")
			r.GuideLine = "Example Associate (EX-099)"
		}, ReasonGuideCode, nil},
		{"locked, line not in the guide", func(r *SetupReply, a *SetupAsk, k *Known) {
			*k = knownWithExam(1)
			r.GuideLine = "Example Professional (EX-200)"
		}, ReasonGuideLine, nil},
		{"locked, line blank", func(r *SetupReply, a *SetupAsk, k *Known) { *k = knownWithExam(1); r.GuideLine = " " }, ReasonFormat, nil},
		{"locked, and a bad rubric", func(r *SetupReply, a *SetupAsk, k *Known) {
			*k = knownWithExam(1)
			r.NewExams[0].Minutes = 9
		}, ReasonFormat, nil},
		{"chosen tidied", func(r *SetupReply, a *SetupAsk, k *Known) {
			r.Chosen = []string{" 10 multiple-response questions ", "", "a", "b", "c", "d", "e", "f", "g", "h", runes(100)}
		}, "", func(t *testing.T, sc SetupClean) {
			if len(sc.Chosen) != MaxChosen || sc.Chosen[0] != "10 multiple-response questions" {
				t.Fatalf("%q", sc.Chosen)
			}
			for _, c := range sc.Chosen {
				if len([]rune(c)) > MaxChosenText {
					t.Fatalf("%q", c)
				}
			}
		}},
		{"chosen long one cut", func(r *SetupReply, a *SetupAsk, k *Known) { r.Chosen = []string{runes(85)} }, "", func(t *testing.T, sc SetupClean) {
			if want := runes(79) + "…"; len(sc.Chosen) != 1 || sc.Chosen[0] != want || len([]rune(sc.Chosen[0])) != MaxChosenText {
				t.Fatalf("%q", sc.Chosen)
			}
		}},
		{"chosen long one cut at a word", func(r *SetupReply, a *SetupAsk, k *Known) {
			r.Chosen = []string{"domain weightings rounded to question counts using largest remainders (19/17/16/13)"}
		}, "", func(t *testing.T, sc SetupClean) {
			if want := "domain weightings rounded to question counts using largest remainders…"; len(sc.Chosen) != 1 || sc.Chosen[0] != want {
				t.Fatalf("%q", sc.Chosen)
			}
		}},
		{"chosen of 80 runes kept", func(r *SetupReply, a *SetupAsk, k *Known) { r.Chosen = []string{runes(80)} }, "", func(t *testing.T, sc SetupClean) {
			if len(sc.Chosen) != 1 || sc.Chosen[0] != runes(80) {
				t.Fatalf("%q", sc.Chosen)
			}
		}},
		{"chosen cut trims trailing marks", func(r *SetupReply, a *SetupAsk, k *Known) {
			r.Chosen = []string{runes(70) + " , ; : ( - / " + runes(20)}
		}, "", func(t *testing.T, sc SetupClean) {
			if want := runes(70) + "…"; len(sc.Chosen) != 1 || sc.Chosen[0] != want {
				t.Fatalf("%q", sc.Chosen)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, a, k := goodSetup(), ask(), known()
			c.edit(&r, &a, &k)
			sc, reason := ValidateSetup(r, a, k)
			if reason != c.want {
				t.Fatalf("reason %q, want %q", reason, c.want)
			}
			// Locked marks the lock reason, and no other.
			if sc.Locked != strings.Contains(c.want, "has papers") {
				t.Fatalf("Locked = %v", sc.Locked)
			}
			if c.then != nil {
				c.then(t, sc)
			}
		})
	}
}

// Each run of letters and digits in the code must be a whole run of the line
// naming the exam, not part of a longer one.
func TestValidateSetupCodeRuns(t *testing.T) {
	for _, c := range []struct{ code, line, want string }{
		{"AZ-10", "Exam AZ-104: Microsoft Azure Administrator", ReasonGuideCode},
		{"EX-100", "Example Associate (EX-100)", ""},
		{"Terraform-003", "HashiCorp Certified: Terraform Associate (003)", ""},
		{"saa-c03", "(SAA-C03)", ""},
	} {
		r, a := goodSetup(), ask()
		r.NewExams[0].Code, r.GuideLine = c.code, c.line
		a.Code, a.Text = c.code, c.line
		if _, reason := ValidateSetup(r, a, known()); reason != c.want {
			t.Errorf("%s against %q: reason %q, want %q", c.code, c.line, reason, c.want)
		}
	}
}

func TestSetupSchemas(t *testing.T) {
	for name, tc := range map[string]struct {
		schema func() ([]byte, error)
		typ    any
	}{
		"find":  {FindSchema, FindReply{}},
		"setup": {SetupSchema, SetupReply{}},
	} {
		raw, err := tc.schema()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "$ref") {
			t.Fatalf("%s: has $ref", name)
		}
		var s map[string]any
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		walkObjects(t, s, name)
		var want []string
		rt := reflect.TypeOf(tc.typ)
		for i := 0; i < rt.NumField(); i++ {
			want = append(want, strings.Split(rt.Field(i).Tag.Get("json"), ",")[0])
		}
		sort.Strings(want)
		got := toStrings(s["required"])
		sort.Strings(got)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: required %v, want %v", name, got, want)
		}
	}
}
