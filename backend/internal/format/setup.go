package format

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
)

// Limits and reasons specific to the exam-setup job.
const (
	MaxFindNote      = 300
	MaxGuideLine     = 300
	MaxGuideMeta     = 120 // version, date
	MaxChosen        = 8
	MaxChosenText    = 80
	ReasonGuideLine  = "its line naming the exam isn't in the guide's text"
	ReasonGuideCode  = "its exam code isn't in the line naming the exam"
	ReasonSetupTopic = "it isn't for the topic the setup was asked for"
)

// FindReply is the setup's find call: where the official guide is.
type FindReply struct {
	GuideURL string `json:"guide_url" jsonschema:"the official exam guide's address on a listed site; empty when you found none"`
	ExamURL  string `json:"exam_url" jsonschema:"the vendor's own page for the exam, with its time limit and format, on a listed site; empty when there's none or it's the guide itself"`
	Note     string `json:"note" jsonschema:"what you searched for and what you found, at most 300 characters"`
}

// SetupReply is the setup's build call: the rubric, built from the pages.
type SetupReply struct {
	Reply     string     `json:"reply" jsonschema:"when you return no exam, why the pages aren't the exam's official guide; otherwise one short line"`
	NewTopics []NewTopic `json:"new_topics" jsonschema:"exactly one entry when the prompt asks for a new topic; otherwise empty"`
	NewExams  []NewExam  `json:"new_exams" jsonschema:"the rubric built from the pages: exactly one entry, or empty when the pages aren't the official guide for this exact code and version"`
	GuideLine string     `json:"guide_line" jsonschema:"the line from the pages that names the exam, copied word for word, at most 300 characters"`
	Version   string     `json:"version" jsonschema:"the guide's version, copied word for word from the pages; empty when they give none"`
	Date      string     `json:"date" jsonschema:"the guide's date, copied word for word from the pages; empty when they give none"`
	Chosen    []string   `json:"chosen" jsonschema:"each value you chose because the pages don't give it, as a short phrase of at most 80 characters, such as 10 multiple-response questions"`
}

// FindSchema is the JSON schema for a FindReply, generated from the Go type.
func FindSchema() ([]byte, error) {
	s, err := jsonschema.For[FindReply](nil)
	if err != nil {
		return nil, err
	}
	nonNullLists(s)
	return json.Marshal(s)
}

// SetupSchema is the JSON schema for a SetupReply, generated from the Go type.
func SetupSchema() ([]byte, error) {
	s, err := jsonschema.For[SetupReply](nil)
	if err != nil {
		return nil, err
	}
	nonNullLists(s)
	return json.Marshal(s)
}

// Source is where a looked-up rubric came from. Only the setup job sets it.
type Source struct{ Title, URL, Version, Date string }

// SetupAsk is what a setup's build call was given.
type SetupAsk struct {
	Code      string // the code the setup was asked for
	Topic     string // the topic's slug
	TopicName string // the new topic's name; empty for an existing topic
	Text      string // every downloaded page's text, as the prompt held it
	Title     string // the guide page's heading, from the download
	URL       string // where the download of the guide page ended
}

// SetupClean is a checked build reply.
type SetupClean struct {
	Clean   Clean    // Topic, Exam, ReplaceExam and Source, for store.ApplyReply
	Chosen  []string // trimmed, blanks dropped, at most MaxChosen, each shortened to at most MaxChosenText runes
	Renamed bool     // the stored code differs from the asked one, ignoring case
	Locked  bool     // the reason is that the exam has papers, so its rubric is locked
}

var codeWordRe = regexp.MustCompile(`[a-z0-9]+`)

// Norm is s lowercased, with dashes and quotes unified and spaces collapsed,
// for comparing what Claude copied with the text it was given.
func Norm(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 0x2010 && r <= 0x2015, r == 0x2212:
			return '-'
		case r == 0x2018, r == 0x2019, r == 0x201A, r == 0x2032:
			return '\''
		case r == 0x201C, r == 0x201D, r == 0x201E, r == 0x2033:
			return '"'
		}
		return r
	}, s)
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// shorten cuts s to at most n runes at a word, ending in "…". With no space in
// its first n-1 runes it keeps those n-1 runes. A trimmed s of n runes or fewer
// is unchanged.
func shorten(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	cut := string([]rune(s)[:n-1])
	if i := strings.LastIndex(cut, " "); i >= 0 {
		return strings.TrimRight(cut[:i], " ,;:(-/") + "…"
	}
	return cut + "…"
}

// ValidateSetup checks a build reply against the downloaded text. A reason
// means nothing may be stored. No reason and no Clean.Exam means the pages
// weren't the guide, and the reply says why.
func ValidateSetup(r SetupReply, ask SetupAsk, k Known) (SetupClean, string) {
	var sc SetupClean
	sc.Clean.Reply = r.Reply
	if len(r.NewExams) == 0 {
		return sc, ""
	}
	e := r.NewExams[0]

	subtopics := k.Subtopics
	var topic *NewTopic
	if ask.TopicName != "" {
		if len(r.NewTopics) == 0 || r.NewTopics[0].Slug != ask.Topic {
			return sc, ReasonSetupTopic
		}
		t := r.NewTopics[0]
		t.Name = ask.TopicName
		if reason := checkTopic(t, k); reason != "" {
			return sc, reason
		}
		topic = &t
		subtopics = map[string]map[string]bool{}
		for slug, subs := range k.Subtopics {
			subtopics[slug] = subs
		}
		subtopics[t.Slug] = map[string]bool{}
		for _, s := range t.Subtopics {
			subtopics[t.Slug][s.Slug] = true
		}
	}
	if e.Topic != ask.Topic {
		return sc, ReasonSetupTopic
	}
	reason, replace, locked := checkExam(e, subtopics, k)
	// A lock counts only once the code is proven to be the guide's, so the
	// guide-line and code checks run first and their reasons win.
	lockReason := ""
	if reason != "" {
		if !locked {
			return sc, reason
		}
		lockReason = reason
	}

	if blank(r.GuideLine) || tooLong(r.GuideLine, MaxGuideLine) {
		return sc, ReasonFormat
	}
	text := Norm(ask.Text)
	line := Norm(r.GuideLine)
	if !strings.Contains(text, line) {
		return sc, ReasonGuideLine
	}
	// Whole runs only: "AZ-10" isn't the code in "(AZ-104)".
	lineWords := codeWordRe.FindAllString(line, -1)
	for _, w := range codeWordRe.FindAllString(strings.ToLower(e.Code), -1) {
		if !slices.Contains(lineWords, w) {
			return sc, ReasonGuideCode
		}
	}
	if lockReason != "" {
		sc.Locked = true
		return sc, lockReason
	}

	src := &Source{Title: ask.Title, URL: ask.URL}
	if v := strings.TrimSpace(r.Version); !tooLong(v, MaxGuideMeta) && v != "" && strings.Contains(text, Norm(v)) {
		src.Version = v
	}
	if d := strings.TrimSpace(r.Date); !tooLong(d, MaxGuideMeta) && d != "" && strings.Contains(text, Norm(d)) {
		src.Date = d
	}

	sc.Clean.Topic = topic
	sc.Clean.Exam = &e
	sc.Clean.ReplaceExam = replace
	sc.Clean.Source = src
	sc.Renamed = !strings.EqualFold(e.Code, ask.Code)
	for _, c := range r.Chosen {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if len(sc.Chosen) == MaxChosen {
			break
		}
		sc.Chosen = append(sc.Chosen, shorten(c, MaxChosenText))
	}
	return sc, ""
}
