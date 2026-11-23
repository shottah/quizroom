package format

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// Limits on a debrief reply.
const (
	MaxDebrief = 8000
	MaxDispute = 600
)

// Reasons something in a debrief reply is dropped. ReasonVoided is the
// store's: the miss was flagged as wrong while Claude was writing.
const (
	ReasonNotMissed       = "not a question the learner missed"
	ReasonSecondLookAlike = "a second look-alike for the same question"
	ReasonLookAlikeShape  = "a look-alike needs the same subtopic and kind as the question it mirrors"
	ReasonNoQuestion      = "no such question in the paper"
	ReasonSecondMistake   = "a second mistake for the same question"
	ReasonVoided          = "the missed question was flagged as wrong"
)

// DebriefReply is what Claude returns for one call of a sitting's debrief.
// Questions are named by their number in the sitting.
type DebriefReply struct {
	Debrief     string         `json:"debrief" jsonschema:"the debrief the learner reads: the patterns behind the misses, the weakest sections and subtopics, and what to study next; empty when the call says to leave it empty"`
	NewMistakes []ExamMistake  `json:"new_mistakes" jsonschema:"mistakes not on the list yet, each explaining one missed question this call writes a look-alike for"`
	LookAlikes  []LookAlike    `json:"look_alikes" jsonschema:"exactly one look-alike for each question number this call asks for"`
	Disputes    []DisputeReply `json:"disputes" jsonschema:"questions whose key you think is wrong; empty when the call says to leave them empty"`
}

// ExamMistake is a wrong belief that explains a missed question.
type ExamMistake struct {
	Key        string `json:"key" jsonschema:"n1, n2, ...: what look-alikes' wrong options reference in their mistake field"`
	Question   int    `json:"question" jsonschema:"the number of the missed question this mistake explains"`
	Belief     string `json:"belief" jsonschema:"the wrong belief, in a short sentence"`
	Correction string `json:"correction" jsonschema:"the correct understanding, in a short sentence"`
}

// LookAlike is a new question on the idea of a missed one.
type LookAlike struct {
	Mirrors  int      `json:"mirrors" jsonschema:"the number of the missed question this look-alike mirrors"`
	Question Question `json:"question" jsonschema:"the look-alike: the same subtopic and kind as the question it mirrors, with a new scenario on the same idea"`
}

// DisputeReply is a question whose key Claude thinks is wrong. The key still
// decides.
type DisputeReply struct {
	Question int    `json:"question" jsonschema:"the number of the question whose key you think is wrong"`
	Reason   string `json:"reason" jsonschema:"why, in a sentence or two"`
}

// DebriefSchema is the JSON schema for a DebriefReply, generated from the Go
// types; the look-alikes' kind enum comes from PaperKinds.
func DebriefSchema() ([]byte, error) {
	s, err := jsonschema.For[DebriefReply](nil)
	if err != nil {
		return nil, err
	}
	nonNullLists(s)
	fillEnums(s.Properties["look_alikes"].Items.Properties["question"], PaperKinds)
	return json.Marshal(s)
}

// Miss is a question the learner missed: its position in the sitting, and the
// topic, subtopic and kind its look-alike must have.
type Miss struct {
	Position        int
	Topic, Subtopic string
	Kind            Kind
}

// DebriefAsk is what one debrief call asked for: look-alikes of Misses, out of
// a sitting of Paper questions. Only the First call writes the debrief and
// the disputes. Explained holds the new mistakes the debrief's earlier calls
// kept: the position of the miss each explains → its merged key, such as
// c1:n1. A look-alike may be tagged with those keys, and no second mistake
// may name those misses.
type DebriefAsk struct {
	Misses    []Miss
	Paper     int
	First     bool
	Explained map[int]string
}

// CleanDebrief is a debrief reply after the checks: only what may be stored.
type CleanDebrief struct {
	Debrief    string
	Mistakes   []ExamMistake
	LookAlikes []LookAlike
	Disputes   []DisputeReply
	Dropped    []Dropped
}

// ValidateDebrief checks one debrief call's reply against what it asked for.
// A later call's debrief and disputes are ignored. A miss gets one new
// mistake in the whole debrief and one look-alike: an earlier call's mistake,
// or else the first of each that passes the checks, so one that fails doesn't
// use the miss up. A tag survives as a listed m<id>, the key of a mistake kept
// from this reply, or an earlier call's merged key. It never modifies r, ask
// or k.
func ValidateDebrief(r DebriefReply, ask DebriefAsk, k Known) CleanDebrief {
	var c CleanDebrief
	misses := make(map[int]Miss, len(ask.Misses))
	for _, m := range ask.Misses {
		misses[m.Position] = m
	}

	if ask.First {
		c.Debrief = head(r.Debrief, MaxDebrief)
		disputed := map[int]bool{}
		for _, d := range r.Disputes {
			if d.Question < 1 || d.Question > ask.Paper || disputed[d.Question] || blank(d.Reason) || tooLong(d.Reason, MaxDispute) {
				c.Dropped = append(c.Dropped, Dropped{fmt.Sprintf("dispute: question %d", d.Question), ReasonNoQuestion})
				continue
			}
			disputed[d.Question] = true
			c.Disputes = append(c.Disputes, d)
		}
	}

	explained, earlier := map[int]bool{}, map[string]bool{}
	for p, key := range ask.Explained {
		explained[p], earlier[key] = true, true
	}
	keys := map[string]bool{}
	for _, m := range r.NewMistakes {
		_, missed := misses[m.Question]
		var reason string
		switch {
		case !missed:
			reason = ReasonNotMissed
		case explained[m.Question]:
			reason = ReasonSecondMistake
		case !keyRe.MatchString(m.Key) || keys[m.Key] || blank(m.Belief) || blank(m.Correction) ||
			tooLong(m.Belief, MaxMistake) || tooLong(m.Correction, MaxMistake):
			reason = ReasonFormat
		}
		if reason != "" {
			c.Dropped = append(c.Dropped, Dropped{"mistake: " + head(m.Belief, 60), reason})
			continue
		}
		explained[m.Question], keys[m.Key] = true, true
		c.Mistakes = append(c.Mistakes, m)
	}

	covered, seen := map[int]bool{}, map[string]bool{}
	for _, la := range r.LookAlikes {
		q := la.Question
		key := StemKey(q.Stem)
		miss, ok := misses[la.Mirrors]
		var reason string
		switch {
		case !ok:
			reason = ReasonNotMissed
		case covered[la.Mirrors]:
			reason = ReasonSecondLookAlike
		case q.Topic != miss.Topic || q.Subtopic != miss.Subtopic || q.Kind != miss.Kind:
			reason = ReasonLookAlikeShape
		default:
			reason = checkQuestion(q, k.Subtopics, PaperKinds, ReasonPaperKind)
			if reason == "" && (k.StemKeys[q.Topic][key] || seen[key]) {
				reason = ReasonDuplicate
			}
		}
		if reason != "" {
			c.Dropped = append(c.Dropped, Dropped{"question: " + head(q.Stem, 60), reason})
			continue
		}
		covered[la.Mirrors], seen[key] = true, true

		q.Options = append([]Option(nil), q.Options...)
		for i, o := range q.Options {
			switch {
			case o.Mistake == "":
			case o.Correct:
				q.Options[i].Mistake = ""
			case strings.HasPrefix(o.Mistake, "m") && k.Mistakes[o.Mistake]:
			case keys[o.Mistake], earlier[o.Mistake]:
			default:
				q.Options[i].Mistake = ""
			}
		}
		la.Question = q
		c.LookAlikes = append(c.LookAlikes, la)
	}
	return c
}
