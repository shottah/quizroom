//go:build smoke

package chat_test

// Real Claude calls, run by hand and never by `make test`: they spend your
// Claude usage. There's one call for each reply format Claude writes, and each
// reply is parsed and checked by the production code: a chat reply
// (TestSmokeRealClaude), one part of an exam paper (TestSmokePaperPart) and a
// sitting's debrief (TestSmokeDebrief).
//
// They need Go and a signed-in `claude` on this machine, and a Postgres for
// their throwaway schemas, such as the test database `make test` uses: start
// it from quizroom/ with `docker compose --profile test up -d test-db`, and
// remove it after with `docker compose --profile test rm -sf test-db`. Then,
// from quizroom/backend/, all three:
//
//	TEST_DATABASE_URL='postgres://test:test@127.0.0.1:55432/test?sslmode=disable' go test -tags smoke -run TestSmoke -count=1 -timeout 45m -v ./internal/chat/
//
// Each test runs the host's own `claude` (your normal login, no throwaway
// config dir) with exactly the runner's command line, then checks the reply
// as the worker does. It proves the schemas and prompts work with the real
// CLI, which the fake runner in the other tests can't.

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"quizroom/internal/chat"
	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/runner"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// claudeCLI makes one call as the runner does: the host's own `claude` with
// the runner's command line and time limit, the default model, and the prompt
// on stdin, in an empty directory. It returns claude's stdout.
func claudeCLI(t *testing.T, system, prompt string, schema []byte) string {
	t.Helper()
	req := runner.Request{System: system, Schema: schema, Model: store.DefaultSettings.Model, TimeoutS: runner.DefaultTimeoutS, Prompt: prompt}
	argv := runner.Argv(req, false)
	run, cancel := context.WithTimeout(ctx, time.Duration(req.TimeoutS)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(run, "claude", argv[1:]...)
	cmd.Stdin = strings.NewReader(req.Prompt)
	cmd.Dir = t.TempDir()
	started := time.Now()
	out, err := cmd.Output()
	t.Logf("claude took %s", time.Since(started).Round(time.Second))
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("claude failed: %v\nstdout: %.2000s\nstderr: %.2000s", err, out, stderr)
	}
	return string(out)
}

// logQuestion shows a checked question in the test log, with its options'
// mistake tags.
func logQuestion(t *testing.T, q format.Question) {
	t.Helper()
	t.Logf("[%s › %s, d%d %s] %s", q.Topic, q.Subtopic, q.Difficulty, q.Kind, q.Stem)
	if q.Code != "" {
		t.Logf("    code (%s):\n%s", q.CodeLang, q.Code)
	}
	for _, o := range q.Options {
		mark := " "
		if o.Correct {
			mark = "✓"
		}
		tag := ""
		if o.Mistake != "" {
			tag = " (" + o.Mistake + ")"
		}
		t.Logf("    %s %s%s — %s", mark, o.Text, tag, o.Explanation)
	}
}

func TestSmokeRealClaude(t *testing.T) {
	st := storetest.New(t)
	snap, err := chat.BuildSnapshot(ctx, st, store.PageContext{Page: "home"})
	if err != nil {
		t.Fatal(err)
	}
	schema, err := format.ReplySchema()
	if err != nil {
		t.Fatal(err)
	}
	out := claudeCLI(t, chat.System(), chat.BuildPrompt(snap, nil, "Write 5 Docker questions about Compose at difficulty 3–5."), schema)
	reply, cost, err := chat.ParseOutput(out)
	if err != nil {
		t.Fatalf("%v\nstdout: %.3000s", err, out)
	}
	known, err := st.Known(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clean := format.Validate(reply, known)
	added, dropped, err := st.ApplyReply(ctx, 0, clean, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("cost $%.4f, reply %q", cost, clean.Reply)
	for _, d := range append(clean.Dropped, dropped...) {
		t.Logf("dropped %s: %s", d.What, d.Reason)
	}
	for _, q := range added {
		t.Logf("[d%d %s] %s", q.Difficulty, q.Kind, q.Stem)
		if q.Code != "" {
			t.Logf("    code (%s):\n%s", q.CodeLang, q.Code)
		}
		for _, o := range q.Options {
			mark := " "
			if o.Correct {
				mark = "✓"
			}
			t.Logf("    %s %s — %s", mark, o.Text, o.Explanation)
		}
	}
	if len(added) < 3 {
		t.Fatalf("only %d questions survived the checks", len(added))
	}
}

// smoke is a small made-up exam in Docker, and what a paper or debrief call
// for it is told and checked against.
type smoke struct {
	exam      store.Exam
	topic     store.Topic
	subtopics []store.Subtopic
	mistakes  []store.Mistake       // the topic's
	listed    []chat.MistakeContext // the topic's, as the prompt lists them
	known     format.Known          // with the topic's mistakes only, as the paper and debrief jobs narrow them
	subtopic  map[string]int64      // slug → ID
}

// smokeExam stores EX-100 in Docker: 30 minutes, and one section of 3
// questions, one of them Choose-N, so a paper is one part and one call.
func smokeExam(t *testing.T, st *store.Store) smoke {
	t.Helper()
	e := format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Container Exam", Minutes: 30, PassMark: 700, PassScale: 1000,
		Choose: 1, DifficultyMin: 3, DifficultyMax: 6, Notes: "Scenario questions about a small team building and running containers.",
		Sections: []format.NewExamSection{{Name: "Images and builds", Questions: 3,
			Covers: "Writing Dockerfiles, base images and package managers, layers and the build cache, and keeping images small."}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var s smoke
	var err error
	if s.topic, err = st.TopicBySlug(ctx, "docker"); err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, s.topic.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	s.exam = exams[0]
	if s.subtopics, err = st.Subtopics(ctx, s.topic.ID); err != nil {
		t.Fatal(err)
	}
	s.subtopic = map[string]int64{}
	slug := map[int64]string{}
	for _, sub := range s.subtopics {
		s.subtopic[sub.Slug], slug[sub.ID] = sub.ID, sub.Slug
	}
	if s.mistakes, err = st.Mistakes(ctx, s.topic.ID); err != nil {
		t.Fatal(err)
	}
	if s.known, err = st.Known(ctx); err != nil {
		t.Fatal(err)
	}
	s.known.Mistakes = map[string]bool{}
	for _, m := range s.mistakes {
		ref := fmt.Sprintf("m%d", m.ID)
		s.listed = append(s.listed, chat.MistakeContext{Ref: ref, Topic: s.topic.Slug, Subtopic: slug[m.SubtopicID], Status: m.Status, Belief: m.Belief})
		s.known.Mistakes[ref] = true
	}
	return s
}

// TestSmokePaperPart writes paper 1 of the made-up exam, which is one part:
// one call for 2 single-answer questions and 1 Choose-N question. The paper
// job asks again for any that fail the checks; here enough must pass, the
// Choose-N one among them, to show the format works.
func TestSmokePaperPart(t *testing.T) {
	st := storetest.New(t)
	s := smokeExam(t, st)
	e := s.exam
	parts := exam.Parts([]int{e.Sections[0].Questions}, e.Choose, exam.PerCall)
	if len(parts) != 1 {
		t.Fatalf("parts %+v, want one", parts)
	}
	p := parts[0]
	c := chat.PaperCall{Exam: e, Topic: s.topic, Subtopics: s.subtopics, Mistakes: s.listed, Section: e.Sections[p.Section],
		Number: 1, Part: 1, Parts: 1, Single: p.Single, Choose: p.Choose}
	schema, err := format.PaperSchema()
	if err != nil {
		t.Fatal(err)
	}
	out := claudeCLI(t, chat.PaperSystem(), chat.BuildPaperPrompt(c), schema)
	reply, cost, err := chat.ParseStructured[format.PaperReply](out)
	if err != nil {
		t.Fatalf("%v\nstdout: %.3000s", err, out)
	}
	ask := format.PartAsk{Topic: s.topic.Slug, Single: c.Single, Choose: c.Choose, DifficultyMin: e.DifficultyMin, DifficultyMax: e.DifficultyMax}
	accepted, dropped := format.ValidatePart(reply, ask, s.known, map[string]bool{})
	want := c.Single + c.Choose
	t.Logf("cost $%.4f: %d of the %d questions asked for passed the checks", cost, len(accepted), want)
	for _, d := range dropped {
		t.Logf("dropped %s: %s", d.What, d.Reason)
	}
	qs := make([]store.PaperQuestion, len(accepted))
	chooses := 0
	for i, q := range accepted {
		logQuestion(t, q)
		qs[i] = store.PaperQuestion{SectionID: c.Section.ID, Position: i + 1, Question: q}
		if q.Kind == format.Choose {
			chooses++
		}
	}
	if len(accepted) > 0 {
		if _, err := st.StorePaper(ctx, e.ID, 0, qs, time.Now().UTC()); err != nil {
			t.Fatalf("storing the paper: %v", err)
		}
	}
	if len(accepted) < want-1 || chooses < c.Choose {
		t.Fatalf("%d of %d questions passed the checks, %d of them Choose-N; want at least %d, with the Choose-N one", len(accepted), want, chooses, want-1)
	}
}

// TestSmokeDebrief debriefs a made-up submitted sitting of the made-up exam:
// question 1 right, question 2 wrong on an option tagged with one of the
// topic's mistakes, and question 3, a Choose TWO, wrong. One call writes the
// debrief and a look-alike for each miss. The debrief job asks again for a
// missing look-alike; here the debrief and at least one look-alike must pass
// the checks, to show the format works.
func TestSmokeDebrief(t *testing.T) {
	st := storetest.New(t)
	s := smokeExam(t, st)
	e := s.exam
	var trap store.Mistake
	for _, m := range s.mistakes {
		if strings.HasPrefix(m.Belief, "Install with apt") {
			trap = m
		}
	}
	if trap.ID == 0 {
		t.Fatalf("the Alpine mistake isn't in Docker's mistakes: %+v", s.mistakes)
	}
	section := e.Sections[0]
	opt := func(correct bool, text, why string) store.Option {
		return store.Option{Text: text, Correct: correct, Explanation: why}
	}
	qs := []store.Question{
		{ID: 1, Kind: "single", SubtopicID: s.subtopic["dockerfile"], SectionID: &section.ID, Difficulty: 4,
			Stem: "A team's Dockerfile copies the whole source tree before installing dependencies, so every code change reinstalls them. Which change makes rebuilds after a code change the FASTEST?",
			Options: []store.Option{
				opt(true, "Copy only the dependency manifest, install, then copy the rest of the source", "The install layer stays cached until the manifest changes, so a code change only reruns the last COPY."),
				opt(false, "Pass --no-cache to every docker build", "That turns the build cache off, so every step runs on every build."),
				opt(false, "Switch to a larger base image with the tools preinstalled", "A bigger base doesn't change which layers a code change invalidates."),
				opt(false, "Merge every instruction into one RUN", "One layer for everything is rebuilt whenever anything in it changes."),
			}},
		{ID: 2, Kind: "single", SubtopicID: s.subtopic["dockerfile"], SectionID: &section.ID, Difficulty: 4,
			Stem: "A service's image is built on alpine:3.20, and its health check needs curl. Which Dockerfile line installs curl and adds the LEAST to the image?",
			Options: []store.Option{
				opt(true, "RUN apk add --no-cache curl", "Alpine's package manager is apk, and --no-cache keeps the package index out of the layer."),
				{Text: "RUN apt-get update && apt-get install -y curl", Explanation: "Alpine has no apt-get, which is Debian's package manager, so the build fails.", MistakeID: trap.ID},
				opt(false, "RUN apk add curl && rm -rf /tmp/*", "Without --no-cache the package index stays in the layer, and it isn't kept in /tmp."),
				opt(false, "Nothing: curl is already in the Alpine base image", "Alpine ships BusyBox wget, not curl."),
			}},
		{ID: 3, Kind: "choose", SubtopicID: s.subtopic["images"], SectionID: &section.ID, Difficulty: 5,
			Stem: "A team wants the production image of a Go service to be as small as possible. Which two changes help MOST?",
			Options: []store.Option{
				opt(true, "Build in a golang stage and copy only the binary into a minimal final stage", "A multi-stage build leaves the compiler and the sources out of the final image."),
				opt(true, "Use a distroless or scratch base for the final stage", "A minimal base adds almost nothing besides the binary."),
				opt(false, "Tag the image with a version instead of latest", "A tag names an image; it doesn't change its size."),
				opt(false, "Run the container with --memory to cap its RAM", "That limits the running container, not the image."),
				opt(false, "Push the image to a private registry", "Where an image is stored doesn't change its size."),
			}},
	}
	right, wrong := true, false
	answers := []store.SittingAnswer{
		{ID: 11, Position: 1, QuestionID: 1, OptionOrder: []int{2, 0, 3, 1}, Chosen: []int{0}, Correct: &right},
		{ID: 12, Position: 2, QuestionID: 2, OptionOrder: []int{1, 3, 0, 2}, Chosen: []int{1}, Correct: &wrong},
		{ID: 13, Position: 3, QuestionID: 3, OptionOrder: []int{4, 0, 2, 1, 3}, Chosen: []int{0, 2}, Marked: true, Correct: &wrong},
	}
	byID := map[int64]store.Question{}
	for _, q := range qs {
		byID[q.ID] = q
	}
	started := time.Now().UTC().Add(-time.Hour)
	submitted := started.Add(21 * time.Minute)
	sit := store.Sitting{ID: 1, StartedAt: started, Deadline: started.Add(time.Duration(e.Minutes) * time.Minute), SubmittedAt: &submitted}
	slugOf := map[int64]string{}
	for _, sub := range s.subtopics {
		slugOf[sub.ID] = sub.Slug
	}
	var items []chat.DebriefItem
	var misses []format.Miss
	for i, a := range answers {
		q := qs[i]
		items = append(items, chat.DebriefItem{Answer: a, Question: q, Section: section.Name, Subtopic: slugOf[q.SubtopicID]})
		if !*a.Correct {
			misses = append(misses, format.Miss{Position: a.Position, Topic: s.topic.Slug, Subtopic: slugOf[q.SubtopicID], Kind: format.Kind(q.Kind)})
		}
	}
	c := chat.DebriefCall{Exam: e, Topic: s.topic, Sitting: sit, Paper: 1, Items: items, Score: exam.SittingScore(e, byID, answers),
		UsedSeconds: exam.UsedSeconds(sit), Subtopics: s.subtopics, Mistakes: s.listed, Ask: []int{2, 3}, First: true}
	schema, err := format.DebriefSchema()
	if err != nil {
		t.Fatal(err)
	}
	out := claudeCLI(t, chat.DebriefSystem(), chat.BuildDebriefPrompt(c), schema)
	reply, cost, err := chat.ParseStructured[format.DebriefReply](out)
	if err != nil {
		t.Fatalf("%v\nstdout: %.3000s", err, out)
	}
	clean := format.ValidateDebrief(reply, format.DebriefAsk{Misses: misses, Paper: len(answers), First: true, Explained: map[int]string{}}, s.known)
	t.Logf("cost $%.4f", cost)
	t.Logf("debrief:\n%s", clean.Debrief)
	for _, d := range clean.Disputes {
		t.Logf("dispute on question %d: %s", d.Question, d.Reason)
	}
	for _, m := range clean.Mistakes {
		t.Logf("new mistake %s for question %d: %s (correction: %s)", m.Key, m.Question, m.Belief, m.Correction)
	}
	for _, la := range clean.LookAlikes {
		t.Logf("look-alike of question %d:", la.Mirrors)
		logQuestion(t, la.Question)
	}
	for _, d := range clean.Dropped {
		t.Logf("dropped %s: %s", d.What, d.Reason)
	}
	if strings.TrimSpace(clean.Debrief) == "" || len(clean.LookAlikes) < len(c.Ask)-1 {
		t.Fatalf("debrief %q and %d of %d look-alikes passed the checks; want the debrief and at least %d", clean.Debrief, len(clean.LookAlikes), len(c.Ask), len(c.Ask)-1)
	}
}
