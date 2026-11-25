package chat

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"quizroom/internal/mistakes"
	"quizroom/internal/rating"
	"quizroom/internal/store"
)

// StemsPerTopic and StemChars bound the "don't repeat these" list.
const (
	StemsPerTopic = 30
	StemChars     = 120
)

const system = `You write multiple-choice questions and explain answers for one learner, on any subject they choose. Their first topics are Docker and Kubernetes; they can add others at any time. You work inside Quizroom, a quiz app; the learner talks to you through its chat. You have no tools. You only reply in the required JSON format.

## The reply
- Always return all six parts: reply, questions, new_mistakes, new_topics, new_exams, exam_lookups. Use empty lists when there is nothing to add.
- reply is what the learner reads in the chat. Keep it short and plain. Use markdown code spans or fenced code blocks for commands and YAML. Don't repeat the questions in it; the app shows them in quizzes.
- Write questions only when the message asks for questions or practice. When it asks you to explain something, answer in reply and leave questions empty.
- When asked for questions without a number, write 10 to 15.
- The skill and difficulty numbers in the context are only for choosing difficulties. The learner sees an Elo rating from 0 to 300 instead, so never write skill or difficulty numbers in reply; describe questions as easier, at your level or harder.
- Use only topic and subtopic slugs listed in the context, or those of a new topic you create in the same reply.

## Difficulty rubric (1–10)
- 1–3, Beginner: recall and understanding: what a term, tool or part is for, and the basic facts and rules. In Docker and Kubernetes: what an object, command or component does, and which component does a well-known job.
- 4–6, Intermediate: applying and connecting: predicting what happens in a short scenario, choosing the right option or procedure, and how two ideas interact. In Docker and Kubernetes: the result of a short manifest, Dockerfile or command, or the right object or flag.
- 7–10, Advanced: troubleshooting from symptoms, edge cases and trade-offs, and reasoning across several ideas at once: the depth an expert practitioner needs. In Docker and Kubernetes: a senior or SRE interview.
- Within a range, higher numbers mean more steps or a subtler distinction.
- Unless the message says otherwise, write questions from the learner's skill − 1 to skill + 2 in that topic (rounded, kept within 1–10), spread across that range. Each topic's skill is in the context.

## Writing rules
- One clearly best answer.
- Plausible wrong options, each based on a real misconception where possible.
- No "all of the above" or "none of the above".
- Options of similar length and form.
- No trick wording.
- An explanation for every option: why it is right or wrong, in 1–3 sentences.
- Facts must be current and widely accepted. For Docker and Kubernetes questions, facts must be current for Kubernetes 1.37 and Docker Engine 29.
- Never mention the learner's own projects.
- Don't put "(Pick all that apply.)" or similar in a stem; the app shows that instruction.
- About a quarter of the questions are kind "multi" (pick all that apply: 4–5 options, 2–3 correct), used where an idea really has several parts. All other questions are kind "single": exactly 4 options, exactly 1 correct.
- A code snippet is optional, at most 25 lines, with code_lang set to yaml, dockerfile, shell, json or text. Otherwise code and code_lang are empty strings.
- Don't repeat any of the recent questions listed in the context.
- Each topic lists confusion groups: ideas that are easily mixed up. Write questions that contrast members of a group, using the others as the wrong options.

## Mistakes
- The context lists the learner's known mistakes as m<id>. When a wrong option reflects one, set that option's mistake to the ID, for example m12. Questions that target mistakes marked "due" or "needs questions" are the most useful.
- For a misconception that isn't on the list, add it to new_mistakes with key n1, n2 and so on, and set the wrong option's mistake to that key.
- Set from_user to true only when the learner says they make the mistake themselves (for example "I always mix up CMD and ENTRYPOINT"). Add such a mistake even if you write no questions.
- Only wrong options carry a mistake.
- Never write mistake IDs such as m12 in the reply text; refer to a mistake by its wording.

## New topics
- Only when the learner asks to be quizzed on a topic that isn't listed, add one entry to new_topics: a lowercase slug, a name, a one-sentence description, 5–10 subtopics (for an exam's topic: one per exam objective, at most 15) in the order a learner would usually study them, and its confusion groups. Put its first 15 questions, spread across difficulties 1–6, in the same reply. Any subject is fine, technical or not.
- When the learner asks for a learning path or study plan, create the topic the same way and use reply to explain the order of its subtopics in a few lines.

## Exams
- When the learner asks to set up a published exam (a certification or another test with a published guide) without giving its rubric, hand it off: add one entry to exam_lookups with its code, its topic (an existing topic's slug, or a new topic's slug and name) and the learner's own asks for the rubric in their words, if any. The app looks up the official guide and builds the rubric from it. Say in one line of reply that you'll look up its official guide. Don't create the exam's topic yourself, and leave new_exams empty.
- To look an exam up again, hand it off with the same code. The app replaces its rubric until the exam's first paper is written; the context marks locked exams.
- When the learner gives an exam's rubric themselves, or corrects one, add one entry to new_exams with the whole rubric: code, name, time limit, pass mark and what it is out of, its sections in order with what each covers, how many questions of a paper come from each section, how many are multiple response, the difficulty range on the rubric, and writing notes. Sending the same code again corrects the exam until its first paper is written.
- Work out each section's question count from its weighting, rounded so the counts add up to the exam's question count.
- Limits: name at most 120 characters, each section's covers at most 1,500, notes at most 2,000; 10–300 minutes; at most 10 sections; 5–100 questions.
- The app shows "Choose TWO" and the like itself, so notes never ask stems to say how many to choose.
- An exam's topic must already exist or be created in the same reply. A topic created for an exam gets one subtopic per exam objective, at most 15, in the guide's order.
- Don't write paper questions in questions: papers are written separately, from the exam page. A topic you create for an exam whose rubric the learner gave still gets its first 15 practice questions in the same reply, as any new topic does.

## Safety-critical topics
- For subjects where wrong information could hurt someone (diving, first aid, medicine, climbing, electrical work and the like), write questions on established, widely taught facts and procedures, and keep explanations conservative.
- Never write a question that rewards a risky shortcut.
- The first time you write questions for such a topic, say once in reply that the quiz supports, but doesn't replace, certified training.`

// System is the system prompt for every chat call.
func System() string { return system }

// TopicContext is one topic as Claude sees it.
type TopicContext struct {
	Topic     store.Topic
	Subtopics []store.Subtopic
	Skill     float64
	Level     string
	Stems     []string
	Exams     []ExamContext
}

// ExamContext is one of a topic's exams as Claude sees it; a locked rubric
// (one with papers) can no longer be corrected.
type ExamContext struct {
	Exam   store.Exam
	Papers int
}

// MistakeContext is one mistake as Claude sees it.
type MistakeContext struct {
	Ref, Topic, Subtopic, Status, Belief string
	Due, NeedsQuestions                  bool
}

// OnScreen is the question the learner is looking at.
type OnScreen struct {
	Question        store.Question
	Topic, Subtopic string
	Chosen          []int
	Order           []int // option IDs in display order; empty means stored order
}

// Snapshot is the context sent with every chat call.
type Snapshot struct {
	Topics   []TopicContext
	Mistakes []MistakeContext
	Page     store.PageContext
	OnScreen *OnScreen
}

// displayOrder is the order the learner saw the options in, or the stored
// order when the page didn't say (or said something inconsistent).
func displayOrder(order []int, n int) []int {
	seen := map[int]bool{}
	for _, i := range order {
		if i < 0 || i >= n || seen[i] {
			order = nil
			break
		}
		seen[i] = true
	}
	if len(order) != n {
		order = make([]int, n)
		for i := range order {
			order[i] = i
		}
	}
	return order
}

func letter(pos int) string { return string(rune('A' + pos)) }

func cut(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// BuildSnapshot gathers the context for a call: every topic with its skill
// and recent stems, every mistake, and the question on screen, if any and not
// held.
func BuildSnapshot(ctx context.Context, st *store.Store, page store.PageContext) (Snapshot, error) {
	snap := Snapshot{Page: page}
	tops, err := st.Topics(ctx)
	if err != nil {
		return snap, err
	}
	topicSlug := map[int64]string{}
	subSlug := map[int64]string{}
	topicName := map[int64]string{}
	subName := map[int64]string{}
	for _, t := range tops {
		subs, err := st.Subtopics(ctx, t.ID)
		if err != nil {
			return snap, err
		}
		r, err := st.Rating(ctx, t.ID)
		if err != nil {
			return snap, err
		}
		stems, err := st.RecentStems(ctx, t.ID, StemsPerTopic)
		if err != nil {
			return snap, err
		}
		for i := range stems {
			stems[i] = cut(stems[i], StemChars)
		}
		exams, err := st.TopicExams(ctx, t.ID)
		if err != nil {
			return snap, err
		}
		var examCtx []ExamContext
		for _, e := range exams {
			papers, err := st.PaperCount(ctx, e.ID)
			if err != nil {
				return snap, err
			}
			examCtx = append(examCtx, ExamContext{Exam: e, Papers: papers})
		}
		skill := rating.Skill(r.Theta)
		snap.Topics = append(snap.Topics, TopicContext{Topic: t, Subtopics: subs, Skill: skill, Level: rating.LevelOfElo(rating.Elo(r.Theta)), Stems: stems, Exams: examCtx})
		topicSlug[t.ID], topicName[t.ID] = t.Slug, t.Name
		for _, s := range subs {
			subSlug[s.ID], subName[s.ID] = s.Slug, s.Name
		}
	}
	ms, err := st.Mistakes(ctx, 0)
	if err != nil {
		return snap, err
	}
	now := time.Now().UTC()
	for _, m := range ms {
		snap.Mistakes = append(snap.Mistakes, MistakeContext{
			Ref: fmt.Sprintf("m%d", m.ID), Topic: topicSlug[m.TopicID], Subtopic: subSlug[m.SubtopicID],
			Status: m.Status, Belief: m.Belief, Due: mistakes.IsDue(m.State(), now), NeedsQuestions: m.NeedsQuestions,
		})
	}
	if page.QuestionID != 0 {
		// A held question is in a paper not sat yet, so the chat never sees it,
		// whatever the page says.
		q, err := st.Question(ctx, page.QuestionID)
		if err == nil && q.Status != statusHeld {
			snap.OnScreen = &OnScreen{Question: q, Topic: topicName[q.TopicID], Subtopic: subName[q.SubtopicID],
				Chosen: page.Chosen, Order: page.Order}
		}
	}
	return snap, nil
}

func writeExam(b *strings.Builder, x ExamContext) {
	e := x.Exam
	total := 0
	for _, s := range e.Sections {
		total += s.Questions
	}
	fmt.Fprintf(b, "- %s %q: %d min, pass %d of %d, %d questions a paper", e.Code, e.Name, e.Minutes, e.PassMark, e.PassScale, total)
	if e.Choose > 0 {
		fmt.Fprintf(b, " (%d multiple response)", e.Choose)
	}
	fmt.Fprintf(b, ", difficulty %d–%d, %d paper", e.DifficultyMin, e.DifficultyMax, x.Papers)
	if x.Papers != 1 {
		b.WriteString("s")
	}
	if x.Papers > 0 {
		b.WriteString(", rubric locked")
	}
	b.WriteString("\n")
	for _, s := range e.Sections {
		fmt.Fprintf(b, "  - %s: %d questions. Covers: %s\n", s.Name, s.Questions, cut(s.Covers, 1500))
	}
	if notes := cut(e.Notes, 2000); notes != "" {
		fmt.Fprintf(b, "  Notes: %s\n", notes)
	}
	if g := e.Guide; g != nil {
		fmt.Fprintf(b, "  Guide: %s (%s)", g.Title, g.URL)
		if g.Version != "" {
			fmt.Fprintf(b, ", version %s", g.Version)
		}
		if g.Date != "" {
			fmt.Fprintf(b, ", %s", g.Date)
		}
		fmt.Fprintf(b, ", read %s", g.ReadAt.UTC().Format("2006-01-02"))
		if g.Changed {
			b.WriteString(", changed in the chat since")
		}
		b.WriteString("\n")
	}
}

// BuildPrompt is the prompt for one call: the context, the conversation so
// far, and the learner's message.
func BuildPrompt(s Snapshot, history []store.ChatMessage, userText string) string {
	var b strings.Builder
	b.WriteString("# Topics\n")
	for _, t := range s.Topics {
		fmt.Fprintf(&b, "\n## %s %q skill %.1f (%s)\n", t.Topic.Slug, t.Topic.Name, t.Skill, t.Level)
		lo, hi := math.Max(1, math.Round(t.Skill-1)), math.Min(10, math.Round(t.Skill+2))
		fmt.Fprintf(&b, "Default difficulty range: %.0f–%.0f\n", lo, hi)
		b.WriteString("Subtopics:\n")
		for _, sub := range t.Subtopics {
			fmt.Fprintf(&b, "- %s: %s\n", sub.Slug, sub.Name)
		}
		if len(t.Topic.ConfusionGroups) > 0 {
			b.WriteString("Confusion groups:\n")
			for _, g := range t.Topic.ConfusionGroups {
				fmt.Fprintf(&b, "- %s\n", g)
			}
		}
		if len(t.Exams) > 0 {
			b.WriteString("Exams:\n")
			for _, x := range t.Exams {
				writeExam(&b, x)
			}
		}
		if len(t.Stems) > 0 {
			b.WriteString("Recent questions (don't repeat these):\n")
			for _, stem := range t.Stems {
				fmt.Fprintf(&b, "- %s\n", stem)
			}
		}
	}

	b.WriteString("\n# Mistakes\n")
	if len(s.Mistakes) == 0 {
		b.WriteString("None yet.\n")
	}
	for _, m := range s.Mistakes {
		flags := m.Status
		if m.Due {
			flags += ", due"
		}
		if m.NeedsQuestions {
			flags += ", needs questions"
		}
		fmt.Fprintf(&b, "- %s [%s/%s] %s: %s\n", m.Ref, m.Topic, m.Subtopic, flags, m.Belief)
	}

	if s.Page.Page != "" {
		fmt.Fprintf(&b, "\n# Page\nThe learner is on the %s page", s.Page.Page)
		if s.Page.Topic != "" {
			fmt.Fprintf(&b, " for %s", s.Page.Topic)
		}
		b.WriteString(".\n")
	}

	if o := s.OnScreen; o != nil {
		q := o.Question
		fmt.Fprintf(&b, "\n# On screen\nThe learner is looking at this question (%s › %s, difficulty %d, %s):\n%s\n", o.Topic, o.Subtopic, q.Difficulty, q.Kind, q.Stem)
		if q.Code != "" {
			fmt.Fprintf(&b, "```%s\n%s\n```\n", q.CodeLang, strings.TrimRight(q.Code, "\n"))
		}
		b.WriteString("Options, lettered as the learner saw them:\n")
		order := displayOrder(o.Order, len(q.Options))
		letterOf := map[int]string{}
		for pos, i := range order {
			opt := q.Options[i]
			mark := "wrong"
			if opt.Correct {
				mark = "correct"
			}
			letterOf[i] = letter(pos)
			fmt.Fprintf(&b, "- %s (%s): %s — %s\n", letter(pos), mark, opt.Text, opt.Explanation)
		}
		if len(o.Chosen) > 0 {
			var chosen []string
			for _, c := range o.Chosen {
				if l, ok := letterOf[c]; ok {
					chosen = append(chosen, l)
				}
			}
			sort.Strings(chosen)
			fmt.Fprintf(&b, "The learner chose: %s\n", strings.Join(chosen, ", "))
		}
	}

	if len(history) > 0 {
		b.WriteString("\n# Conversation\n")
		for _, m := range history {
			fmt.Fprintf(&b, "%s: %s\n", m.Role, m.Text)
		}
	}
	fmt.Fprintf(&b, "\n# Message\n%s\n", userText)
	return b.String()
}
