package chat

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/mistakes"
	"quizroom/internal/store"
)

// PaperRetries is how many times a part is asked again for what is missing;
// EarlierStems is how many stems of the exam's earlier papers a call sees.
const (
	PaperRetries = 2
	EarlierStems = 150
)

// msgPaperShort fails a paper job with a part still short after every try.
const msgPaperShort = "Claude couldn't finish %s paper %d: %s still needed %s after %d tries, so no paper was stored. Press Retry."

// paperRules are the rules for writing an exam-style question. Paper calls
// use them, and so do the debrief's look-alikes (debriefSystem); what only a
// paper call may do is in paperSystem.
const paperRules = `## Writing rules
- Scenario stems with the exam's qualifiers, such as "MOST cost-effective" or "LEAST operational overhead": a short situation and its requirements, then a question asking which option meets them best.
- One best answer: only the correct option, or for Choose-N only the correct set, meets every requirement in the stem.
- Kind "single": exactly 4 options, 1 correct. Kind "choose" (multiple response): 5–6 options, 2–3 correct; the learner picks as many as are correct.
- Don't write "(Choose two.)" or similar in a stem; the app shows it.
- Plausible wrong options, each based on a real misconception where possible.
- Options of similar length and form. No "all of the above" or "none of the above", and no trick wording.
- An explanation for every option: why it is right or wrong, in 1–3 sentences.
- Difficulty within the exam's range, on the 1–10 rubric: 1–3 recall and understanding, 4–6 applying ideas to a scenario, 7–10 troubleshooting, edge cases and trade-offs across several ideas.
- Facts current for the exam guide, in the exam's own naming for products, services and terms. Follow the exam's writing notes.
- A code snippet is optional, at most 25 lines, with code_lang set to yaml, dockerfile, shell, json or text. Otherwise code and code_lang are empty strings.`

const paperSystem = `You write practice papers for one learner's exam, to the rubric they set up. You work inside Quizroom, a quiz app. A paper is written over several calls, and each call writes part of one section: the prompt's "This call" says how many questions of each kind. You have no tools. You only reply in the required JSON format.

## The reply
- questions holds exactly the questions "This call" asks for, all for that section: no more and no fewer. "Single-answer" means kind "single" and "Choose-N" means kind "choose".
- Every question uses the exam's topic slug, and the slug of the subtopic its idea belongs to, from the prompt's list.
- Write new scenarios, not ones from earlier papers, and don't repeat a question already in this paper.
- Never invent new mistakes: tag a wrong option only with a listed ID such as m12. Leave mistake empty when none fits; a correct option never has one.

` + paperRules

// PaperSystem is the system prompt for every paper-writing call.
func PaperSystem() string { return paperSystem }

// PaperCall is what one paper-writing call is told: the rubric, the paper and
// part it writes for, how many questions of each kind are still missing, and
// the stems to steer clear of.
type PaperCall struct {
	Exam                                store.Exam
	Topic                               store.Topic
	Subtopics                           []store.Subtopic
	Mistakes                            []MistakeContext
	Section                             store.ExamSection
	Number, Part, Parts, Single, Choose int
	Written, Earlier                    []string // stems already in this paper, and in the exam's earlier papers
}

// count is "1 question" or "5 questions".
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// asked is what a call must write, such as "6 single-answer questions and 2
// Choose-N questions", leaving out a kind it needs none of.
func asked(single, choose int) string {
	var parts []string
	if single > 0 {
		parts = append(parts, count(single, "single-answer question"))
	}
	if choose > 0 {
		parts = append(parts, count(choose, "Choose-N question"))
	}
	return strings.Join(parts, " and ")
}

func writeStems(b *strings.Builder, stems []string, none string) {
	if len(stems) == 0 {
		b.WriteString(none + "\n")
	}
	for _, s := range stems {
		fmt.Fprintf(b, "- %s\n", cut(s, StemChars))
	}
}

// writeExamIntro opens the prompt of every paper and debrief call: the exam,
// its topic, what a paper holds, and the writing notes.
func writeExamIntro(b *strings.Builder, e store.Exam, topic string) {
	total := 0
	for _, s := range e.Sections {
		total += s.Questions
	}
	fmt.Fprintf(b, "# Exam\n%s %q, in topic %s.\nA paper has %s", e.Code, e.Name, topic, count(total, "question"))
	if e.Choose > 0 {
		fmt.Fprintf(b, ", %d of them Choose-N (multiple response)", e.Choose)
	}
	fmt.Fprintf(b, ", written at difficulty %d–%d.\n", e.DifficultyMin, e.DifficultyMax)
	if notes := cut(e.Notes, format.MaxNotes); notes != "" {
		fmt.Fprintf(b, "Writing notes: %s\n", notes)
	}
}

// BuildPaperPrompt is the prompt for one paper-writing call.
func BuildPaperPrompt(c PaperCall) string {
	var b strings.Builder
	e := c.Exam
	writeExamIntro(&b, e, c.Topic.Slug)
	b.WriteString("\n## Sections\n")
	for _, s := range e.Sections {
		fmt.Fprintf(&b, "- %s: %s. Covers: %s\n", s.Name, count(s.Questions, "question"), cut(s.Covers, format.MaxCovers))
	}

	fmt.Fprintf(&b, "\n# This call\nPaper %d, part %d of %d: %s.\n", c.Number, c.Part, c.Parts, c.Section.Name)
	fmt.Fprintf(&b, "%s covers: %s\n", c.Section.Name, cut(c.Section.Covers, format.MaxCovers))
	fmt.Fprintf(&b, "Write exactly %s for this section.\n", asked(c.Single, c.Choose))

	b.WriteString("\n# Subtopics\n")
	for _, s := range c.Subtopics {
		fmt.Fprintf(&b, "- %s: %s\n", s.Slug, s.Name)
	}
	b.WriteString("\n# Mistakes you may tag\n")
	if len(c.Mistakes) == 0 {
		b.WriteString("None.\n")
	}
	for _, m := range c.Mistakes {
		fmt.Fprintf(&b, "- %s [%s]: %s\n", m.Ref, m.Subtopic, m.Belief)
	}
	b.WriteString("\n# Already in this paper (don't repeat)\n")
	writeStems(&b, c.Written, "None yet.")
	b.WriteString("\n# Earlier papers of this exam (use new scenarios)\n")
	writeStems(&b, c.Earlier, "None: this is the exam's first paper.")
	return b.String()
}

// mistakeContexts are one topic's mistakes as Claude sees them.
func mistakeContexts(topic string, subs []store.Subtopic, ms []store.Mistake, now time.Time) []MistakeContext {
	slug := map[int64]string{}
	for _, s := range subs {
		slug[s.ID] = s.Slug
	}
	out := make([]MistakeContext, 0, len(ms))
	for _, m := range ms {
		out = append(out, MistakeContext{Ref: fmt.Sprintf("m%d", m.ID), Topic: topic, Subtopic: slug[m.SubtopicID],
			Status: m.Status, Belief: m.Belief, Due: mistakes.IsDue(m.State(), now), NeedsQuestions: m.NeedsQuestions})
	}
	return out
}

// paperStart loads what every call of a paper job shares: the exam and its
// topic, subtopics and mistakes, the earlier papers' stems, and the paper's
// number, which is for wording only (StorePaper numbers the stored paper).
// Known is what the calls' questions are checked against; its mistakes are
// the topic's alone.
func (w *Worker) paperStart(ctx context.Context, examID int64) (PaperCall, format.Known, error) {
	var c PaperCall
	var err error
	if c.Exam, err = w.St.Exam(ctx, examID); err != nil {
		return c, format.Known{}, err
	}
	tops, err := w.St.Topics(ctx)
	if err != nil {
		return c, format.Known{}, err
	}
	found := false
	for _, t := range tops {
		if t.ID == c.Exam.TopicID {
			c.Topic, found = t, true
		}
	}
	if !found {
		return c, format.Known{}, store.ErrNotFound
	}
	if c.Subtopics, err = w.St.Subtopics(ctx, c.Topic.ID); err != nil {
		return c, format.Known{}, err
	}
	ms, err := w.St.Mistakes(ctx, c.Topic.ID)
	if err != nil {
		return c, format.Known{}, err
	}
	c.Mistakes = mistakeContexts(c.Topic.Slug, c.Subtopics, ms, time.Now().UTC())
	if c.Earlier, err = w.St.PaperStems(ctx, c.Exam.ID, EarlierStems); err != nil {
		return c, format.Known{}, err
	}
	papers, err := w.St.PaperCount(ctx, c.Exam.ID)
	if err != nil {
		return c, format.Known{}, err
	}
	c.Number = papers + 1
	known, err := w.St.Known(ctx)
	if err != nil {
		return c, format.Known{}, err
	}
	// A paper's questions are the topic's, so they're tagged only with the
	// topic's mistakes: the ones the prompt lists. Another topic's would get
	// a hit when a sitting picks the option.
	known.Mistakes = map[string]bool{}
	for _, m := range ms {
		known.Mistakes[fmt.Sprintf("m%d", m.ID)] = true
	}
	return c, known, nil
}

// paper writes a whole exam paper. The rubric is split into parts, each part
// gets up to 1 + PaperRetries calls that ask for what is still missing (a
// reply that doesn't match the format counts as one of them), and the paper
// is stored in one transaction only once every part is complete. A part
// still short fails the job, as does any other runner or Claude error, and a
// busy runner requeues it to start again from the first part; either way
// nothing is stored.
func (w *Worker) paper(ctx context.Context, job *store.Job) error {
	fail := func(err error) error { return w.St.FailJob(ctx, job.ID, userMessage(err)) }
	c, known, err := w.paperStart(ctx, job.Request.ExamID)
	if err != nil {
		return fail(err)
	}
	schema, err := format.PaperSchema()
	if err != nil {
		return fail(err)
	}
	e := c.Exam
	sizes := make([]int, len(e.Sections))
	for i, s := range e.Sections {
		sizes[i] = s.Questions
	}
	parts := exam.Parts(sizes, e.Choose, exam.PerCall)
	bySection := make([][]format.Question, len(e.Sections))
	written := map[string]bool{}
	cost := 0.0
	c.Parts = len(parts)
	for i, p := range parts {
		c.Part, c.Section, c.Single, c.Choose = i+1, e.Sections[p.Section], p.Single, p.Choose
		if err := w.St.SetJobProgress(ctx, job.ID, fmt.Sprintf("Writing %s paper %d: part %d of %d", e.Code, c.Number, c.Part, c.Parts)); err != nil {
			return fail(err)
		}
		for try := 0; try <= PaperRetries && c.Single+c.Choose > 0; try++ {
			stdout, err := w.run(ctx, PaperSystem(), BuildPaperPrompt(c), schema)
			if errors.Is(err, ErrBusy) {
				return w.requeue(ctx, job.ID)
			}
			var reply format.PaperReply
			var callCost float64
			if err == nil {
				reply, callCost, err = ParseStructured[format.PaperReply](stdout)
			}
			cost += callCost
			if errors.Is(err, ErrFormat) {
				continue // a malformed reply is one of the part's tries
			}
			if err != nil {
				return fail(err)
			}
			ask := format.PartAsk{Topic: c.Topic.Slug, Single: c.Single, Choose: c.Choose, DifficultyMin: e.DifficultyMin, DifficultyMax: e.DifficultyMax}
			accepted, _ := format.ValidatePart(reply, ask, known, written)
			for _, q := range accepted {
				written[format.StemKey(q.Stem)] = true
				c.Written = append(c.Written, q.Stem)
				bySection[p.Section] = append(bySection[p.Section], q)
				if q.Kind == format.Choose {
					c.Choose--
				} else {
					c.Single--
				}
			}
		}
		if left := c.Single + c.Choose; left > 0 {
			return w.St.FailJob(ctx, job.ID, fmt.Sprintf(msgPaperShort, e.Code, c.Number, c.Section.Name, count(left, "question"), 1+PaperRetries))
		}
	}

	placed := exam.Assemble(bySection, rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())))
	qs := make([]store.PaperQuestion, len(placed))
	for i, pl := range placed {
		qs[i] = store.PaperQuestion{SectionID: e.Sections[pl.Section].ID, Position: i + 1, Question: pl.Question}
	}
	number, err := w.St.StorePaper(ctx, e.ID, job.ID, qs, time.Now().UTC())
	if err != nil {
		return fail(err)
	}
	text := fmt.Sprintf("Paper %d is ready: %s.", number, count(len(qs), "question"))
	return w.St.FinishJob(ctx, job.ID, store.JobResult{Added: len(qs), Dropped: []string{}, CostUSD: cost, Reply: text}, text)
}
