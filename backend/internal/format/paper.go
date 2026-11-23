package format

import (
	"encoding/json"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Reasons specific to writing an exam paper.
const (
	ReasonRange = "difficulty was outside the exam's range"
	ReasonExtra = "more questions than the paper needs"
)

// PaperReply is what Claude returns for one call of writing an exam paper.
type PaperReply struct {
	Questions []Question `json:"questions" jsonschema:"exactly the questions asked for"`
}

// PartAsk is what one paper-writing call asked for.
type PartAsk struct {
	Topic                        string
	Single, Choose               int
	DifficultyMin, DifficultyMax int
}

// PaperSchema is the JSON schema for a PaperReply, generated from the Go
// types; the kind enum comes from PaperKinds.
func PaperSchema() ([]byte, error) {
	s, err := jsonschema.For[PaperReply](nil)
	if err != nil {
		return nil, err
	}
	nonNullLists(s)
	fillEnums(s.Properties["questions"].Items, PaperKinds)
	return json.Marshal(s)
}

// ValidatePart checks one call's questions against what it asked for. It
// never modifies written (the stem keys of the paper so far). Paper calls
// never add mistakes, so an option keeps its tag only when it is an existing
// mistake on a wrong option.
func ValidatePart(r PaperReply, ask PartAsk, k Known, written map[string]bool) (accepted []Question, dropped []Dropped) {
	seen := map[string]bool{}
	singles, chooses := 0, 0
	for _, q := range r.Questions {
		key := StemKey(q.Stem)
		reason := checkQuestion(q, k.Subtopics, PaperKinds, ReasonPaperKind)
		switch {
		case reason != "":
		case q.Topic != ask.Topic:
			reason = ReasonUnknown
		case q.Difficulty < ask.DifficultyMin || q.Difficulty > ask.DifficultyMax:
			reason = ReasonRange
		case k.StemKeys[q.Topic][key] || written[key] || seen[key]:
			reason = ReasonDuplicate
		case q.Kind == Single && singles >= ask.Single, q.Kind == Choose && chooses >= ask.Choose:
			reason = ReasonExtra
		}
		if reason != "" {
			dropped = append(dropped, Dropped{"question: " + head(q.Stem, 60), reason})
			continue
		}
		seen[key] = true
		if q.Kind == Single {
			singles++
		} else {
			chooses++
		}
		q.Options = append([]Option(nil), q.Options...)
		for i, o := range q.Options {
			if o.Mistake != "" && (o.Correct || !strings.HasPrefix(o.Mistake, "m") || !k.Mistakes[o.Mistake]) {
				q.Options[i].Mistake = ""
			}
		}
		accepted = append(accepted, q)
	}
	return accepted, dropped
}
