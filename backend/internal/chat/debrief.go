package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/mistakes"
	"quizroom/internal/store"
)

// LookAlikesPerCall is the most look-alikes one debrief call writes;
// DebriefRetries is how many times the misses still without one are asked
// for again.
const (
	LookAlikesPerCall = 10
	DebriefRetries    = 2
)

// msgDebriefEmpty fails a debrief job whose first call never wrote the debrief.
const msgDebriefEmpty = "Claude's debrief came back empty, so nothing was stored. Press Retry."

// msgDebriefStored finishes a debrief job for a sitting that already has its
// debrief: a retry after a restart cut the first job short once it was
// stored, or two presses at once.
const msgDebriefStored = "This sitting already has its debrief."

// Question statuses: a question flagged as wrong (in a paper, a voided one),
// and a paper's question not sat yet.
const (
	statusFlagged = "flagged"
	statusHeld    = "held"
)

const debriefSystem = `You debrief one learner's sitting of a practice exam paper, and write look-alike questions for what they missed. You work inside Quizroom, a quiz app. A long debrief is written over several calls: the prompt's "This call" says what each one writes. You have no tools. You only reply in the required JSON format.

## The reply
- Always return all four parts: debrief, new_mistakes, look_alikes and disputes. Use empty lists when there is nothing to add.
- debrief is what the learner reads on the sitting's results page. It covers, in this order: the patterns behind the misses (for example, picking the most secure answer when the question asked for the least operational overhead), the weakest sections and subtopics, and what to study next. Keep it plain and short, in paragraphs, with markdown code spans and **bold** where they help. Refer to questions by their number. Never write skill or difficulty numbers, or mistake IDs such as m12.
- The answer key decides what is right. If you think a key is wrong, add a dispute with the question number and why; never tell the learner they were right.
- new_mistakes: one new mistake per miss that a misconception explains, skipping any already listed (tag with its ID instead). Each has a key n1, n2 and so on, the number of the question it explains, the wrong belief and the correct understanding. A miss that a slip explains needs no mistake.
- The listed mistakes include the ones this debrief added in earlier calls, keyed like c1:n1, each with the question it explains. That question gets no second mistake: tag with its key.
- look_alikes: exactly one look-alike for each question number asked for: the same subtopic and kind, a new scenario on the same idea. mirrors is that question's number, and the look-alike uses the exam's topic slug.
- Tag a look-alike's wrong options with the mistake the miss revealed: a listed ID such as m12 or c1:n1, or the key of a mistake in new_mistakes. Leave mistake empty when none fits; a correct option never has one.
- When "This call" says "Leave debrief and disputes empty", return an empty debrief and no disputes.

` + paperRules

// DebriefSystem is the system prompt for every debrief call.
func DebriefSystem() string { return debriefSystem }

// DebriefItem is one question of a sitting as its debrief sees it: the
// learner's answer, the question with its key, the name of its rubric section
// and the slug of its subtopic.
type DebriefItem struct {
	Answer            store.SittingAnswer
	Question          store.Question
	Section, Subtopic string
}

// DebriefCall is what one debrief call is told: the rubric, the sitting and
// its score, its questions, the topic's subtopics and mistakes, the new
// mistakes the debrief's earlier calls kept, and which misses this call
// writes look-alikes for. Only the First call writes the debrief and the
// disputes.
type DebriefCall struct {
	Exam        store.Exam
	Topic       store.Topic
	Sitting     store.Sitting
	Paper       int           // the paper's number
	Items       []DebriefItem // the sitting's questions by position, voided ones left out
	Score       exam.Score
	UsedSeconds int
	Subtopics   []store.Subtopic
	Mistakes    []MistakeContext
	Added       []format.ExamMistake // keyed as merged, such as c1:n1
	Ask         []int                // the positions of the misses this call writes look-alikes for
	First       bool
}

// right is a submitted answer's verdict; an unanswered question is wrong.
func right(a store.SittingAnswer) bool { return a.Correct != nil && *a.Correct }

func verdict(a store.SittingAnswer) string {
	if right(a) {
		return "right"
	}
	return "wrong"
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

// writeItem writes a question in full: its options lettered as the learner
// saw them, with the key, the explanations and the traps, then the learner's
// choice and review mark.
func writeItem(b *strings.Builder, it DebriefItem) {
	a, q := it.Answer, it.Question
	fmt.Fprintf(b, "\n## Question %d: %s › %s, kind %s, %s\n%s\n", a.Position, it.Section, it.Subtopic, q.Kind, verdict(a), q.Stem)
	if q.Code != "" {
		fmt.Fprintf(b, "```%s\n%s\n```\n", q.CodeLang, strings.TrimRight(q.Code, "\n"))
	}
	b.WriteString("Options, lettered as the learner saw them:\n")
	letterOf := map[int]string{}
	for pos, i := range displayOrder(a.OptionOrder, len(q.Options)) {
		o := q.Options[i]
		mark := "wrong"
		switch {
		case o.Correct:
			mark = "correct"
		case o.MistakeID != 0:
			mark = fmt.Sprintf("wrong, trap m%d", o.MistakeID)
		}
		letterOf[i] = letter(pos)
		fmt.Fprintf(b, "- %s (%s): %s — %s\n", letter(pos), mark, o.Text, o.Explanation)
	}
	var chosen []string
	for _, i := range a.Chosen {
		if l, ok := letterOf[i]; ok {
			chosen = append(chosen, l)
		}
	}
	slices.Sort(chosen)
	if len(chosen) == 0 {
		b.WriteString("The learner left it unanswered.\n")
	} else {
		fmt.Fprintf(b, "The learner chose: %s\n", strings.Join(chosen, ", "))
	}
	if a.Marked {
		b.WriteString("Marked for review.\n")
	}
}

// BuildDebriefPrompt is the prompt for one debrief call. The First call gets
// every missed or marked question in full and a line for each other one; a
// later call gets its own misses in full and a line for the rest.
func BuildDebriefPrompt(c DebriefCall) string {
	var b strings.Builder
	e := c.Exam
	writeExamIntro(&b, e, c.Topic.Slug)
	fmt.Fprintf(&b, "Pass mark: %d of %d. The guide line is about %d%% right, only a rough guide, since the real exam's score is scaled.\n",
		e.PassMark, e.PassScale, exam.GuidePercent(e.PassMark, e.PassScale))

	sc := c.Score
	fmt.Fprintf(&b, "\n# Sitting\nPaper %d", c.Paper)
	if c.Sitting.Resit {
		b.WriteString(", a resit")
	}
	fmt.Fprintf(&b, ". Score: %d of %d right (%d%%). Time used: %d of %d minutes", sc.Right, sc.Counted, sc.Percent, c.UsedSeconds/60, e.Minutes)
	if c.Sitting.TimedOut {
		b.WriteString(", and time ran out")
	}
	b.WriteString(".\nVoided questions are left out.\n")
	b.WriteString("\n## Sections\n")
	for i, s := range sc.Sections {
		fmt.Fprintf(&b, "- %s: %d of %d right", s.Name, s.Right, s.Counted)
		if i < len(e.Sections) {
			fmt.Fprintf(&b, ". Covers: %s", cut(e.Sections[i].Covers, format.MaxCovers))
		}
		b.WriteString("\n")
	}

	b.WriteString("\n# Subtopics\n")
	for _, s := range c.Subtopics {
		fmt.Fprintf(&b, "- %s: %s\n", s.Slug, s.Name)
	}
	b.WriteString("\n# Mistakes\n")
	if len(c.Mistakes) == 0 && len(c.Added) == 0 {
		b.WriteString("None yet.\n")
	}
	for _, m := range c.Mistakes {
		fmt.Fprintf(&b, "- %s [%s] %s: %s\n", m.Ref, m.Subtopic, m.Status, m.Belief)
	}
	subtopicAt := map[int]string{}
	for _, it := range c.Items {
		subtopicAt[it.Answer.Position] = it.Subtopic
	}
	for _, m := range c.Added {
		fmt.Fprintf(&b, "- %s [%s] new in this debrief, for question %d: %s\n", m.Key, subtopicAt[m.Question], m.Question, m.Belief)
	}

	b.WriteString("\n# Missed and marked questions\n")
	var others []DebriefItem
	for _, it := range c.Items {
		full := slices.Contains(c.Ask, it.Answer.Position)
		if c.First {
			full = !right(it.Answer) || it.Answer.Marked
		}
		if full {
			writeItem(&b, it)
		} else {
			others = append(others, it)
		}
	}
	if len(others) == len(c.Items) {
		b.WriteString("None.\n")
	}
	b.WriteString("\n# Other questions\n")
	if len(others) == 0 {
		b.WriteString("None.\n")
	}
	for _, it := range others {
		fmt.Fprintf(&b, "- %d: %s › %s, %s\n", it.Answer.Position, it.Section, it.Subtopic, verdict(it.Answer))
	}

	b.WriteString("\n# This call\n")
	if c.First {
		b.WriteString("Write the debrief, and a dispute for any question whose key you think is wrong.\n")
	}
	switch len(c.Ask) {
	case 0:
		b.WriteString("Write no look-alikes and no new mistakes.\n")
	case 1:
		fmt.Fprintf(&b, "Write one look-alike for question %d.\nNew mistakes may only name that question.\n", c.Ask[0])
	default:
		fmt.Fprintf(&b, "Write one look-alike for each of questions %s.\nNew mistakes may only name those questions.\n", joinInts(c.Ask))
	}
	if !c.First {
		b.WriteString("Leave debrief and disputes empty.\n")
	}
	return b.String()
}

// debriefPlan is what every call of a debrief job shares.
type debriefPlan struct {
	call         DebriefCall
	known        format.Known                // what look-alikes are checked against
	answers      map[int]store.SittingAnswer // every answer of the sitting, by position
	items        map[int]DebriefItem         // the questions that count, by position
	misses       []format.Miss               // in position order
	examMistakes int                         // the topic's exam mistakes when the job started
}

// examMistakes counts the mistakes that debriefs added.
func examMistakes(ms []store.Mistake) int {
	n := 0
	for _, m := range ms {
		if m.Source == string(mistakes.Exam) {
			n++
		}
	}
	return n
}

// debriefStart loads a submitted sitting with its answers and questions, the
// exam, its topic's subtopics and mistakes, and what the look-alikes are
// checked against. The misses are the wrong answers, unanswered ones
// included, to questions not voided. A sitting that already has its debrief
// gives store.ErrDebriefStored, before any call to Claude.
func (w *Worker) debriefStart(ctx context.Context, sittingID int64) (debriefPlan, error) {
	d := debriefPlan{answers: map[int]store.SittingAnswer{}, items: map[int]DebriefItem{}}
	c := &d.call
	var err error
	if c.Sitting, err = w.St.Sitting(ctx, sittingID); err != nil {
		return d, err
	}
	if c.Sitting.SubmittedAt == nil {
		return d, exam.ErrNotSubmitted
	}
	if c.Sitting.Debrief != "" {
		return d, store.ErrDebriefStored
	}
	p, err := w.St.Paper(ctx, c.Sitting.PaperID)
	if err != nil {
		return d, err
	}
	c.Paper = p.Number
	if c.Exam, err = w.St.Exam(ctx, p.ExamID); err != nil {
		return d, err
	}
	tops, err := w.St.Topics(ctx)
	if err != nil {
		return d, err
	}
	found := false
	for _, t := range tops {
		if t.ID == c.Exam.TopicID {
			c.Topic, found = t, true
		}
	}
	if !found {
		return d, store.ErrNotFound
	}
	if c.Subtopics, err = w.St.Subtopics(ctx, c.Topic.ID); err != nil {
		return d, err
	}
	ms, err := w.St.Mistakes(ctx, c.Topic.ID)
	if err != nil {
		return d, err
	}
	c.Mistakes = mistakeContexts(c.Topic.Slug, c.Subtopics, ms, time.Now().UTC())
	d.examMistakes = examMistakes(ms)

	answers, err := w.St.SittingAnswers(ctx, sittingID)
	if err != nil {
		return d, err
	}
	qs, err := w.St.PaperQuestions(ctx, p.ID)
	if err != nil {
		return d, err
	}
	byID := map[int64]store.Question{}
	for _, q := range qs {
		byID[q.ID] = q
	}
	c.Score = exam.SittingScore(c.Exam, byID, answers)
	c.UsedSeconds = exam.UsedSeconds(c.Sitting)
	section, slug := map[int64]string{}, map[int64]string{}
	for _, s := range c.Exam.Sections {
		section[s.ID] = s.Name
	}
	for _, s := range c.Subtopics {
		slug[s.ID] = s.Slug
	}
	for _, a := range answers {
		d.answers[a.Position] = a
		q, ok := byID[a.QuestionID]
		if !ok {
			return d, fmt.Errorf("sitting %d: question %d isn't in paper %d", sittingID, a.QuestionID, p.ID)
		}
		if q.Status == statusFlagged {
			continue
		}
		it := DebriefItem{Answer: a, Question: q, Subtopic: slug[q.SubtopicID]}
		if q.SectionID != nil {
			it.Section = section[*q.SectionID]
		}
		c.Items = append(c.Items, it)
		d.items[a.Position] = it
		if !right(a) {
			d.misses = append(d.misses, format.Miss{Position: a.Position, Topic: c.Topic.Slug, Subtopic: it.Subtopic, Kind: format.Kind(q.Kind)})
		}
	}

	if d.known, err = w.St.Known(ctx); err != nil {
		return d, err
	}
	// Look-alikes join the topic's bank, so they're tagged only with the
	// topic's mistakes: the ones the prompt lists.
	d.known.Mistakes = map[string]bool{}
	for _, m := range ms {
		d.known.Mistakes[fmt.Sprintf("m%d", m.ID)] = true
	}
	return d, nil
}

// written records a look-alike's stem, so a later call can't repeat it.
func (d *debriefPlan) written(q format.Question) {
	if d.known.StemKeys[q.Topic] == nil {
		d.known.StemKeys[q.Topic] = map[string]bool{}
	}
	d.known.StemKeys[q.Topic][format.StemKey(q.Stem)] = true
}

// chunks splits positions into calls of at most n. There's always at least
// one call, so a sitting with no misses still gets its debrief.
func chunks(positions []int, n int) [][]int {
	var out [][]int
	for len(positions) > n {
		out = append(out, positions[:n])
		positions = positions[n:]
	}
	return append(out, positions)
}

// debrief writes a submitted sitting's debrief. The misses are spread over
// calls of LookAlikesPerCall; the first call also writes the debrief and the
// disputes. Each call gets up to 1 + DebriefRetries tries that ask again for
// the misses still without a look-alike (a reply that doesn't match the
// format counts as one), and the first call's tries ask again for the debrief
// while it is blank. A debrief still blank fails the job; a miss still
// without a look-alike is left without one. A miss gets one new mistake in
// the whole debrief: later calls see the earlier ones' and may tag with them.
// Everything is stored in one transaction at the end. Any other runner or
// Claude error fails the job, and a busy runner requeues it to start again;
// either way nothing is stored. A sitting has one debrief: when it already
// has its debrief, before the calls or by the time they're stored, the job
// finishes with msgDebriefStored and stores nothing.
func (w *Worker) debrief(ctx context.Context, job *store.Job) error {
	fail := func(err error) error { return w.St.FailJob(ctx, job.ID, userMessage(err)) }
	stored := func(cost float64) error {
		return w.St.FinishJob(ctx, job.ID, store.JobResult{Dropped: []string{}, CostUSD: cost, Reply: msgDebriefStored}, msgDebriefStored)
	}
	d, err := w.debriefStart(ctx, job.Request.SittingID)
	if errors.Is(err, store.ErrDebriefStored) {
		return stored(0)
	}
	if err != nil {
		return fail(err)
	}
	schema, err := format.DebriefSchema()
	if err != nil {
		return fail(err)
	}
	c := d.call
	missAt := map[int]format.Miss{}
	positions := make([]int, len(d.misses))
	for i, m := range d.misses {
		missAt[m.Position], positions[i] = m, m.Position
	}
	var (
		text      string
		disputes  []store.Dispute
		ms        []store.DebriefMistake
		las       []store.DebriefLookAlike
		explained = map[int]string{} // a miss's position → the merged key of its new mistake
		cost      float64
		calls     int
	)
	for i, chunk := range chunks(positions, LookAlikesPerCall) {
		pending, needText := chunk, i == 0
		for try := 0; try <= DebriefRetries && (needText || len(pending) > 0); try++ {
			calls++
			c.Ask, c.First = pending, needText
			stdout, err := w.run(ctx, DebriefSystem(), BuildDebriefPrompt(c), schema)
			if errors.Is(err, ErrBusy) {
				return w.requeue(ctx, job.ID)
			}
			var reply format.DebriefReply
			var callCost float64
			if err == nil {
				reply, callCost, err = ParseStructured[format.DebriefReply](stdout)
			}
			cost += callCost
			if errors.Is(err, ErrFormat) {
				continue // a malformed reply is one of the call's tries
			}
			if err != nil {
				return fail(err)
			}
			ask := format.DebriefAsk{Paper: len(d.answers), First: c.First, Explained: explained}
			for _, p := range pending {
				ask.Misses = append(ask.Misses, missAt[p])
			}
			clean := format.ValidateDebrief(reply, ask, d.known)
			if c.First && clean.Debrief != "" {
				text, needText = clean.Debrief, false
				for _, dr := range clean.Disputes {
					disputes = append(disputes, store.Dispute{Position: dr.Question, QuestionID: d.answers[dr.Question].QuestionID, Reason: dr.Reason})
				}
			}
			// Every call numbers its keys from n1, so they're renamed per call,
			// and later calls list and may tag with them under that name.
			prefix := fmt.Sprintf("c%d:", calls)
			for _, m := range clean.Mistakes {
				it := d.items[m.Question]
				m.Key = prefix + m.Key
				explained[m.Question] = m.Key
				c.Added = append(c.Added, m)
				ms = append(ms, store.DebriefMistake{Key: m.Key, AnswerID: it.Answer.ID, SubtopicID: it.Question.SubtopicID,
					Belief: m.Belief, Correction: m.Correction})
			}
			mirrored := map[int]bool{}
			for _, la := range clean.LookAlikes {
				q := la.Question
				for j, o := range q.Options {
					if strings.HasPrefix(o.Mistake, "n") {
						q.Options[j].Mistake = prefix + o.Mistake
					}
				}
				it := d.items[la.Mirrors]
				las = append(las, store.DebriefLookAlike{MirrorsID: it.Question.ID, SubtopicID: it.Question.SubtopicID, Question: q})
				d.written(q)
				mirrored[la.Mirrors] = true
			}
			pending = slices.DeleteFunc(slices.Clone(pending), func(p int) bool { return mirrored[p] })
		}
		if needText {
			return w.St.FailJob(ctx, job.ID, msgDebriefEmpty)
		}
	}

	added, _, err := w.St.ApplyDebrief(ctx, c.Sitting.ID, job.ID, text, ms, las, disputes, time.Now().UTC())
	if errors.Is(err, store.ErrDebriefStored) {
		return stored(cost)
	}
	if err != nil {
		return fail(err)
	}
	reply := fmt.Sprintf("Your %s paper %d debrief is ready: %s to drill.", c.Exam.Code, c.Paper, count(len(added), "look-alike"))
	// Only a debrief adds exam mistakes, and jobs run one at a time, so the
	// topic's exam mistakes now, less those when the job started, are the new
	// ones: a belief already listed was reused, and a flagged miss's dropped.
	after, countErr := w.St.Mistakes(ctx, c.Topic.ID)
	if n := examMistakes(after) - d.examMistakes; countErr == nil && n > 0 {
		reply += fmt.Sprintf(" %s added to your list.", count(n, "new mistake"))
	}
	// The debrief is stored, so the job is done even if that count failed.
	if err := w.St.FinishJob(ctx, job.ID, store.JobResult{Added: len(added), Dropped: []string{}, CostUSD: cost, Reply: reply}, reply); err != nil {
		return err
	}
	return countErr
}
