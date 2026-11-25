package chat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"quizroom/internal/chat"
	"quizroom/internal/format"
	"quizroom/internal/guide"
	"quizroom/internal/runner"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// fakeGuides stands in for the guide reader: Allowed checks a real site list,
// and Read runs onRead, when set, then returns a fixed result.
type fakeGuides struct {
	sites  guide.Sites
	result guide.Result
	err    error
	onRead func()   // what happens while the guide is being read
	reads  []string // guide URLs Read was asked for
	exams  []string // the exam page URLs Read was given with them
}

func (f *fakeGuides) Allowed(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	return f.sites.Check(u)
}

func (f *fakeGuides) SiteList() []string { return f.sites.List() }

func (f *fakeGuides) Read(_ context.Context, _, g, e string) (guide.Result, error) {
	f.reads = append(f.reads, g)
	f.exams = append(f.exams, e)
	if f.onRead != nil {
		f.onRead()
	}
	return f.result, f.err
}

// newGuides reads res, from the default site list.
func newGuides(res guide.Result) *fakeGuides {
	sites, _ := guide.NewSites("")
	return &fakeGuides{sites: sites, result: res}
}

// structuredJSON is claude's output for a call whose structured reply is v.
func structuredJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "result", "is_error": false, "result": "", "structured_output": v, "total_cost_usd": 0.02})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func findJSON(t *testing.T, r format.FindReply) string   { return structuredJSON(t, r) }
func setupJSON(t *testing.T, r format.SetupReply) string { return structuredJSON(t, r) }

const (
	examGuideURL = "https://docs.aws.amazon.com/ex/ex-100.html"
	examPageURL  = "https://aws.amazon.com/certification/ex-100/"
)

// findReply is the find call's answer: EX-100's guide and its exam page.
func findReply() format.FindReply {
	return format.FindReply{GuideURL: examGuideURL, ExamURL: examPageURL, Note: "Found the guide on docs.aws.amazon.com."}
}

// guideResult is EX-100's guide as downloaded: the guide page, and the exam
// page on aws.amazon.com.
func guideResult() guide.Result {
	return guide.Result{
		Guide: guide.Page{URL: examGuideURL, Title: "Example Associate (EX-100)",
			Text: "Example Associate (EX-100)\nVersion 1.1\nOctober 29, 2026\nDomain 1: Secure design\nDomain 2: Resilient design"},
		Exam: &guide.Page{URL: examPageURL, Title: "EX-100 exam",
			Text: "Example Associate (EX-100)\n130 minutes\nMultiple choice and multiple response"},
	}
}

// setupReply is the build call's rubric for EX-100 in Docker, from guideResult.
func setupReply() format.SetupReply {
	return format.SetupReply{
		Reply:     "Built from the guide.",
		NewTopics: []format.NewTopic{},
		NewExams: []format.NewExam{{Topic: "docker", Code: "EX-100", Name: "Example Associate", Minutes: 130, PassMark: 720, PassScale: 1000,
			Choose: 10, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario questions.",
			Sections: []format.NewExamSection{{Name: "Domain 1: Secure design", Questions: 19, Covers: "Secure design"},
				{Name: "Domain 2: Resilient design", Questions: 17, Covers: "Resilient design"}}}},
		GuideLine: "Example Associate (EX-100)",
		Version:   "1.1",
		Date:      "October 29, 2026",
		Chosen:    []string{"10 multiple-response questions", "difficulty 4–8"},
	}
}

func setupRequest() store.SetupRequest { return store.SetupRequest{Code: "EX-100", Topic: "docker"} }

// queueSetup queues a setup job with its card, as the chat's hand-off does.
func queueSetup(t *testing.T, st *store.Store, r store.SetupRequest) int64 {
	t.Helper()
	id, err := st.CreateChatJob(ctx, fmt.Sprintf(chat.SetupCard, r.Code), "request", store.JobRequest{Kind: store.JobSetup, Setup: &r})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// runSetup processes the next job with a worker that reads guides with g, and
// returns what it logged, which stays out of the test output.
func runSetup(t *testing.T, st *store.Store, f *fakeRunner, g chat.GuideReader) string {
	t.Helper()
	var logged bytes.Buffer
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(&logged)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(out); log.SetFlags(flags) })
	w := &chat.Worker{St: st, Runner: &chat.Client{BaseURL: f.srv.URL}, Guides: g, Sleep: func(time.Duration) {}}
	if ok, err := w.ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	return logged.String()
}

// callTime is the time in a setup call's log line, which varies.
var callTime = regexp.MustCompile(`(?m)^(setup .+ (?:find|build): )[^,]*,`)

// statsLines is what a setup job logged, with each call's time shown as 0s.
func statsLines(logged string) string { return callTime.ReplaceAllString(logged, "${1}0s,") }

// lockedExam sets up EX-100 in Docker and writes its first paper, which locks
// its rubric.
func lockedExam(t *testing.T, st *store.Store) {
	t.Helper()
	ex := paperExam(t, st)
	f := newFakeRunner(t, paperJSON(t, partA("one")...), paperJSON(t, partB("one")...))
	id := writePaper(t, st, ex)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if job, _ := st.Job(ctx, id); job.Status != "done" {
		t.Fatalf("paper job %+v", job)
	}
}

// buildPrompt is the prompt of a setup's build call, the second of its two.
func buildPrompt(t *testing.T, f *fakeRunner) string {
	t.Helper()
	if len(f.requests) != 2 {
		t.Fatalf("%d calls, want the find and build calls", len(f.requests))
	}
	return f.requests[1].Prompt
}

// examsIn lists a topic's exams.
func examsIn(t *testing.T, st *store.Store, slug string) []store.Exam {
	t.Helper()
	topic, err := st.TopicBySlug(ctx, slug)
	if err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	return exams
}

func TestSetupJobSetsUpExam(t *testing.T) {
	st := storetest.New(t)
	f := newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply()))
	g := newGuides(guideResult())
	id := queueSetup(t, st, setupRequest())
	logged := runSetup(t, st, f, g)

	if len(f.requests) != 2 || !f.requests[0].Web || f.requests[1].Web {
		t.Fatalf("runner calls %+v", f.requests)
	}
	// Each call logs its time, searches, permission denials, turns and cost.
	if want := "setup EX-100 find: 0s, 0 searches, 0 permission denials, 0 turns, $0.0200\n" +
		"setup EX-100 build: 0s, 0 searches, 0 permission denials, 0 turns, $0.0200\n"; statsLines(logged) != want {
		t.Fatalf("logged %q, want %q", logged, want)
	}
	for i, want := range []struct{ system, field string }{{chat.FindSystem(), `"guide_url"`}, {chat.SetupSystem(), `"guide_line"`}} {
		r := f.requests[i]
		if r.System != want.system || !strings.Contains(string(r.Schema), want.field) || r.Model != "sonnet" || r.TimeoutS != 600 {
			t.Fatalf("call %d: %+v", i+1, r)
		}
	}
	if !slices.Equal(g.reads, []string{examGuideURL}) || !slices.Equal(g.exams, []string{examPageURL}) {
		t.Fatalf("read %q with exam pages %q", g.reads, g.exams)
	}

	exams := examsIn(t, st, "docker")
	if len(exams) != 1 || exams[0].Code != "EX-100" || len(exams[0].Sections) != 2 || exams[0].Guide == nil {
		t.Fatalf("exams %+v", exams)
	}
	stored := *exams[0].Guide
	if stored.ReadAt.IsZero() {
		t.Fatalf("guide %+v has no read time", stored)
	}
	stored.ReadAt = time.Time{}
	if want := (store.ExamGuide{Title: "Example Associate (EX-100)", URL: examGuideURL, Version: "1.1", Date: "October 29, 2026"}); stored != want {
		t.Fatalf("guide %+v, want %+v", stored, want)
	}

	want := "Set up exam EX-100 in Docker: 2 sections, 36 questions a paper.\n" +
		"From Example Associate (EX-100) on docs.aws.amazon.com, version 1.1 (October 29, 2026).\n" +
		"Not in the guide, so Claude chose: 10 multiple-response questions, difficulty 4–8."
	if got := lastMessage(t, st); got != want {
		t.Fatalf("assistant message %q, want %q", got, want)
	}
	if v, err := (&chat.Service{St: st}).Job(ctx, id); err != nil || v.Status != "done" || v.Kind != "setup" || v.Added != 1 || v.Reply != want {
		t.Fatalf("job view %+v, %v", v, err)
	}
	job, _ := st.Job(ctx, id)
	if job.Result == nil || math.Abs(job.Result.CostUSD-0.04) > 1e-9 {
		t.Fatalf("result %+v", job.Result)
	}
	if want := "Setting up EX-100: building the rubric from 2 pages from docs.aws.amazon.com and aws.amazon.com…"; job.Progress != want {
		t.Fatalf("progress %q, want %q", job.Progress, want)
	}
	if next, err := st.PendingJob(ctx); err != nil || next != nil {
		t.Fatalf("a job was queued after the setup: %v, %v", next, err)
	}
}

// The find call is sent only the code, the date and the sites; the build call
// none of the learner's mistakes, messages, questions or rating.
func TestSetupPromptsCarryNoLearnerData(t *testing.T) {
	st := storetest.New(t)
	storetest.AddQuestions(t, st, "docker", "compose", 3, 4)
	if _, err := (&chat.Service{St: st}).Send(ctx, "my private note", store.PageContext{Page: "home"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := worker(st, newFakeRunner(t, claudeJSON(t, reply("Noted.")))).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	f := newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply()))
	g := newGuides(guideResult())
	queueSetup(t, st, setupRequest())
	runSetup(t, st, f, g)
	build := buildPrompt(t, f)
	if want := chat.BuildFindPrompt("EX-100", time.Now().UTC(), g.SiteList()); f.requests[0].Prompt != want {
		t.Fatalf("find prompt %q, want %q", f.requests[0].Prompt, want)
	}
	if !strings.Contains(build, "Domain 1: Secure design") {
		t.Fatalf("the build prompt lacks the guide:\n%s", build)
	}
	docker, _ := st.TopicBySlug(ctx, "docker")
	stems, _ := st.RecentStems(ctx, docker.ID, 50)
	topics, _ := st.Topics(ctx)
	var beliefs []string
	for _, topic := range topics {
		ms, _ := st.Mistakes(ctx, topic.ID)
		for _, m := range ms {
			beliefs = append(beliefs, m.Belief)
		}
	}
	if len(stems) != 3 || len(beliefs) == 0 {
		t.Fatalf("%d stems and %d mistakes to look for", len(stems), len(beliefs))
	}
	for _, s := range slices.Concat([]string{"my private note", "Elo", "skill"}, stems, beliefs) {
		if strings.Contains(build, s) {
			t.Errorf("the build prompt holds %q", s)
		}
	}
}

func TestSetupJobNewTopicQueuesFirstQuestions(t *testing.T) {
	st := storetest.New(t)
	subs := []format.NewSubtopic{{Slug: "secure", Name: "Secure design"}, {Slug: "resilient", Name: "Resilient design"},
		{Slug: "performant", Name: "High-performing design"}, {Slug: "costs", Name: "Cost-optimized design"}, {Slug: "services", Name: "Services in scope"}}
	r := setupReply()
	r.NewTopics = []format.NewTopic{{Slug: "aws-saa", Name: "AWS Solutions Architect", Description: "The EX-100 exam's objectives.",
		Subtopics: subs, ConfusionGroups: []string{"backup and disaster recovery"}}}
	r.NewExams[0].Topic = "aws-saa"
	f := newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, r))
	queueSetup(t, st, store.SetupRequest{Code: "EX-100", Topic: "aws-saa", TopicName: "AWS SAA"})
	runSetup(t, st, f, newGuides(guideResult()))

	if p := buildPrompt(t, f); !strings.Contains(p, `Topic: a new topic, slug aws-saa, name "AWS SAA". Create it in new_topics.`) {
		t.Fatalf("build prompt:\n%s", p)
	}
	topic, err := st.TopicBySlug(ctx, "aws-saa")
	if err != nil || topic.Name != "AWS SAA" {
		t.Fatalf("topic %+v, %v", topic, err)
	}
	stored, _ := st.Subtopics(ctx, topic.ID)
	var got []format.NewSubtopic
	for _, s := range stored {
		got = append(got, format.NewSubtopic{Slug: s.Slug, Name: s.Name})
	}
	if !slices.Equal(got, subs) {
		t.Fatalf("subtopics %+v, want %+v", got, subs)
	}
	if exams := examsIn(t, st, "aws-saa"); len(exams) != 1 || exams[0].Code != "EX-100" {
		t.Fatalf("exams %+v", exams)
	}

	h, _ := st.ChatHistory(ctx, 2)
	if len(h) != 2 {
		t.Fatalf("history %+v", h)
	}
	replyMsg, card := h[0], h[1]
	if replyMsg.Role != "assistant" || !strings.HasPrefix(replyMsg.Text, "Created topic AWS SAA with 5 subtopics.\nSet up exam EX-100 in AWS SAA:") {
		t.Fatalf("reply %+v", replyMsg)
	}
	if card.Role != "user" || card.Kind != "request" || card.Text != "You asked Claude for your first 30 AWS SAA questions." || card.JobID == nil {
		t.Fatalf("card %+v", card)
	}
	next, err := st.Job(ctx, *card.JobID)
	if err != nil || next.Status != "queued" || next.Request.Kind != "" || !next.Request.Generate || next.Request.Page.Topic != "aws-saa" {
		t.Fatalf("next job %+v, %v", next, err)
	}
	// It is the request the topic's button sends for a topic with no
	// questions, so a press now finds it pending.
	if acc, err := (&chat.Service{St: st}).Generate(ctx, "aws-saa"); err != nil || acc.JobID != *card.JobID {
		t.Fatalf("a press queued job %d, %v; want the setup's job %d", acc.JobID, err, *card.JobID)
	}
}

func TestSetupJobNoGuide(t *testing.T) {
	st := storetest.New(t)
	for _, c := range []struct{ note, line string }{
		{"Searched for XYZ-123; only training sites.", "Searched for XYZ-123; only training sites.\n"},
		{" " + strings.Repeat("n", 400), strings.Repeat("n", format.MaxFindNote) + "\n"},
		{"  ", ""},
	} {
		f := newFakeRunner(t, findJSON(t, format.FindReply{Note: c.note}))
		g := newGuides(guideResult())
		id := queueSetup(t, st, store.SetupRequest{Code: "XYZ-123", Topic: "docker"})
		runSetup(t, st, f, g)
		want := "I couldn't find an official exam guide for XYZ-123 on the exam vendors' sites I can read, so nothing was set up.\n" + c.line +
			"You can write its rubric in the chat. If its guide is on another site, that site can be added to EXAM_SITES (see the README)."
		job, _ := st.Job(ctx, id)
		if job.Status != "done" || job.Result == nil || job.Result.Added != 0 || math.Abs(job.Result.CostUSD-0.02) > 1e-9 {
			t.Fatalf("job %+v result %+v", job, job.Result)
		}
		if got := lastMessage(t, st); got != want {
			t.Fatalf("assistant message %q, want %q", got, want)
		}
		if len(g.reads) != 0 || len(f.requests) != 1 {
			t.Fatalf("read %q after %d calls", g.reads, len(f.requests))
		}
		if job.Progress != "Setting up XYZ-123: searching for its exam guide…" {
			t.Fatalf("progress %q", job.Progress)
		}
	}
}

func TestSetupJobGuideOffList(t *testing.T) {
	st := storetest.New(t)
	find := findReply()
	find.GuideURL = "https://example.org/guide"
	f := newFakeRunner(t, findJSON(t, find))
	g := newGuides(guideResult())
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, f, g)
	want := "The guide I found for EX-100 is on example.org, which isn't one of the sites I can read, so nothing was set up. If it's the vendor's own site, it can be added to EXAM_SITES (see the README)."
	if job, _ := st.Job(ctx, id); job.Status != "done" || lastMessage(t, st) != want {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if len(g.reads) != 0 || len(f.requests) != 1 {
		t.Fatalf("read %q after %d calls", g.reads, len(f.requests))
	}
}

// An exam page off the list is left out, and the setup goes on without it.
func TestSetupJobExamPageOffList(t *testing.T) {
	st := storetest.New(t)
	find := findReply()
	find.ExamURL = "https://example.org/ex-100"
	g := newGuides(guideResult())
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, find), setupJSON(t, setupReply())), g)
	if !slices.Equal(g.exams, []string{""}) {
		t.Fatalf("Read was given exam pages %q", g.exams)
	}
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result == nil || job.Result.Added != 1 {
		t.Fatalf("job %+v", job)
	}
}

func TestSetupJobPDF(t *testing.T) {
	st := storetest.New(t)
	find := findReply()
	find.GuideURL = "https://docs.aws.amazon.com/ex/ex-100.pdf"
	f := newFakeRunner(t, findJSON(t, find))
	g := newGuides(guide.Result{})
	g.err = &guide.PDFError{URL: find.GuideURL}
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, f, g)
	want := "The official guide for EX-100 is a PDF, which I can't read yet, so nothing was set up. You can write its rubric in the chat."
	job, _ := st.Job(ctx, id)
	if job.Status != "done" || lastMessage(t, st) != want {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if len(f.requests) != 1 || !slices.Equal(g.reads, []string{find.GuideURL}) {
		t.Fatalf("read %q after %d calls", g.reads, len(f.requests))
	}
	if job.Progress != "Setting up EX-100: reading its guide on docs.aws.amazon.com…" {
		t.Fatalf("progress %q", job.Progress)
	}
}

func TestSetupJobNotTheGuide(t *testing.T) {
	st := storetest.New(t)
	r := setupReply()
	r.NewExams, r.Reply = []format.NewExam{}, "These pages are for EX-099."
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, r)), newGuides(guideResult()))
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result == nil || job.Result.Added != 0 || lastMessage(t, st) != "These pages are for EX-099." {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 0 {
		t.Fatalf("exams %+v", exams)
	}
}

func TestSetupJobFailedCheck(t *testing.T) {
	st := storetest.New(t)
	r := setupReply()
	r.GuideLine = "Example Professional (EX-100)"
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, r)), newGuides(guideResult()))
	want := "Claude's EX-100 rubric failed a check (its line naming the exam isn't in the guide's text), so nothing was set up. Press Retry."
	if job, _ := st.Job(ctx, id); job.Status != "failed" || job.Error != want || lastMessage(t, st) != want {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 0 {
		t.Fatalf("exams %+v", exams)
	}
}

// A reply naming a locked exam's code that isn't in the guide's line fails
// like any failed code check, so Retry shows; it isn't a finished lock.
func TestSetupJobLockedCodeNotInGuide(t *testing.T) {
	st := storetest.New(t)
	lockedExam(t, st) // EX-100, with a paper
	res := guideResult()
	res.Guide.Text = strings.ReplaceAll(res.Guide.Text, "EX-100", "EX-099")
	res.Exam.Text = strings.ReplaceAll(res.Exam.Text, "EX-100", "EX-099")
	r := setupReply() // names EX-100, the locked exam's code
	r.GuideLine = "Example Associate (EX-099)"
	id := queueSetup(t, st, store.SetupRequest{Code: "EX-099", Topic: "docker"})
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, r)), newGuides(res))
	job, _ := st.Job(ctx, id)
	if job.Status != "failed" || job.Error != fmt.Sprintf("Claude's EX-099 rubric failed a check (%s), so nothing was set up. Press Retry.", format.ReasonGuideCode) {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 1 || exams[0].Name != "Example Certification" || exams[0].Guide != nil {
		t.Fatalf("exams %+v", exams)
	}
}

func TestSetupJobReadError(t *testing.T) {
	st := storetest.New(t)
	g := newGuides(guide.Result{})
	g.err = errors.New("the page answered 500")
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply())), g)
	want := "Couldn't read the EX-100 guide (the page answered 500), so nothing was set up. Press Retry."
	if job, _ := st.Job(ctx, id); job.Status != "failed" || job.Error != want {
		t.Fatalf("job %+v", job)
	}
}

func TestSetupJobBusyRequeues(t *testing.T) {
	st := storetest.New(t)
	id := queueSetup(t, st, setupRequest())
	g := newGuides(guideResult())
	for _, replies := range [][]any{{409}, {findJSON(t, findReply()), 409}} {
		f := newFakeRunner(t, replies...)
		runSetup(t, st, f, g)
		if len(f.requests) != len(replies) {
			t.Fatalf("%d calls, want %d", len(f.requests), len(replies))
		}
		if job, _ := st.Job(ctx, id); job.Status != "queued" || job.Progress != "" {
			t.Fatalf("a busy runner on call %d requeues the job: %+v", len(replies), job)
		}
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 0 {
		t.Fatalf("exams %+v", exams)
	}
}

func TestSetupJobLockedBeforeAnyCall(t *testing.T) {
	st := storetest.New(t)
	lockedExam(t, st)
	f := newFakeRunner(t)
	g := newGuides(guideResult())
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, f, g)
	want := "EX-100 has papers, so its rubric is locked. Nothing was looked up."
	if job, _ := st.Job(ctx, id); job.Status != "done" || lastMessage(t, st) != want {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if len(f.requests) != 0 || len(g.reads) != 0 {
		t.Fatalf("read %q after %d calls", g.reads, len(f.requests))
	}
}

// Looking an exam up again before its first paper replaces its rubric, and
// records the guide it now comes from.
func TestSetupJobLooksUpAgain(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st) // EX-100, written in the chat
	other := format.NewExam{Topic: "docker", Code: "EX-200", Name: "Example Professional", Minutes: 180, PassMark: 750, PassScale: 1000,
		DifficultyMin: 5, DifficultyMax: 9, Sections: []format.NewExamSection{{Name: "Section A", Questions: 10, Covers: "Everything"}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &other}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f := newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply()))
	queueSetup(t, st, setupRequest())
	runSetup(t, st, f, newGuides(guideResult()))
	if p := buildPrompt(t, f); !strings.Contains(p, "Other exams in this topic: EX-200\n") {
		t.Fatalf("the build prompt should list only the topic's other exams:\n%s", p)
	}
	want := "Updated the EX-100 rubric: 2 sections, 36 questions a paper.\nFrom Example Associate (EX-100) on docs.aws.amazon.com, version 1.1 (October 29, 2026).\n"
	if got := lastMessage(t, st); !strings.HasPrefix(got, want) {
		t.Fatalf("assistant message %q, want it to start %q", got, want)
	}
	exams := examsIn(t, st, "docker")
	if len(exams) != 2 || exams[0].ID != ex.ID || exams[0].Name != "Example Associate" || exams[0].Guide == nil || exams[0].Guide.URL != examGuideURL {
		t.Fatalf("exams %+v", exams)
	}
}

// A topic that exists by the time the setup runs counts as existing, though
// the hand-off asked for it as a new topic.
func TestSetupJobTopicNowExists(t *testing.T) {
	st := storetest.New(t)
	f := newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply()))
	queueSetup(t, st, store.SetupRequest{Code: "EX-100", Topic: "docker", TopicName: "Containers"})
	runSetup(t, st, f, newGuides(guideResult()))
	if p := buildPrompt(t, f); !strings.Contains(p, `Topic: docker "Docker", an existing topic.`) {
		t.Fatalf("build prompt:\n%s", p)
	}
	if got := lastMessage(t, st); !strings.HasPrefix(got, "Set up exam EX-100 in Docker: ") {
		t.Fatalf("assistant message %q", got)
	}
	if next, err := st.PendingJob(ctx); err != nil || next != nil {
		t.Fatalf("a job was queued after the setup: %v, %v", next, err)
	}
}

func TestSetupJobRenamed(t *testing.T) {
	st := storetest.New(t)
	res := guideResult()
	res.Guide.Text = strings.ReplaceAll(res.Guide.Text, "EX-100", "EX-101")
	// A page's title comes from a site the app doesn't control, so it is cut to
	// 120 runes where it's stored and shown.
	res.Guide.Title = strings.Repeat("ü", 500)
	title := strings.Repeat("ü", 120)
	r := setupReply()
	r.NewExams[0].Code, r.GuideLine = "EX-101", "Example Associate (EX-101)"
	queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, r)), newGuides(res))
	want := "Set up exam EX-101 in Docker: 2 sections, 36 questions a paper.\n" +
		"The guide's code is EX-101, not EX-100, so the exam is stored as EX-101.\n" +
		"From " + title + " on docs.aws.amazon.com, version 1.1 (October 29, 2026).\n" +
		"Not in the guide, so Claude chose: 10 multiple-response questions, difficulty 4–8."
	if got := lastMessage(t, st); got != want {
		t.Fatalf("assistant message %q, want %q", got, want)
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 1 || exams[0].Code != "EX-101" || exams[0].Guide == nil || exams[0].Guide.Title != title {
		t.Fatalf("exams %+v", exams)
	}
}

// A chosen item that was shortened ends in "…", and the message adds no "."
// after it.
func TestSetupJobShortenedChosenItem(t *testing.T) {
	st := storetest.New(t)
	r := setupReply()
	r.Chosen = []string{"10 multiple-response questions", "domain weightings rounded to question counts using largest remainders (19/17/16/13)"}
	queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, r)), newGuides(guideResult()))
	want := "Not in the guide, so Claude chose: 10 multiple-response questions, domain weightings rounded to question counts using largest remainders…"
	if got := lastMessage(t, st); !strings.HasSuffix(got, "\n"+want) {
		t.Fatalf("assistant message %q, want it to end with %q", got, want)
	}
}

// A guide page with no title is "the official guide", where it's stored and in
// the finish message.
func TestSetupJobUntitledGuide(t *testing.T) {
	st := storetest.New(t)
	res := guideResult()
	res.Guide.Title = ""
	queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply())), newGuides(res))
	want := "Set up exam EX-100 in Docker: 2 sections, 36 questions a paper.\n" +
		"From the official guide on docs.aws.amazon.com, version 1.1 (October 29, 2026).\n" +
		"Not in the guide, so Claude chose: 10 multiple-response questions, difficulty 4–8."
	if got := lastMessage(t, st); got != want {
		t.Fatalf("assistant message %q, want %q", got, want)
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 1 || exams[0].Guide == nil || exams[0].Guide.Title != "the official guide" {
		t.Fatalf("exams %+v", exams)
	}
}

// When the guide's code isn't the one asked for and its exam has papers, Retry
// can't help: the job finishes, and nothing is stored.
func TestSetupJobRenamedToLockedExam(t *testing.T) {
	st := storetest.New(t)
	lockedExam(t, st) // EX-100, with a paper
	id := queueSetup(t, st, store.SetupRequest{Code: "EX-099", Topic: "docker"})
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply())), newGuides(guideResult()))
	want := "The guide's code is EX-100, and EX-100 has papers, so its rubric is locked. Nothing was set up."
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result == nil || job.Result.Added != 0 || lastMessage(t, st) != want {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 1 || exams[0].Code != "EX-100" || exams[0].Name != "Example Certification" || exams[0].Guide != nil {
		t.Fatalf("exams %+v", exams)
	}
}

// A paper written while the setup runs locks the exam after the checks, which
// read what was known when the job began. The store drops the rubric, and the
// job finishes as for any other lock.
func TestSetupJobLockedWhileRunning(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st) // EX-100, with no paper yet
	g := newGuides(guideResult())
	g.onRead = func() {
		q := examQ("Which base image keeps the paper's build small?", format.Single)
		if _, err := st.StorePaper(ctx, ex.ID, 0, []store.PaperQuestion{{SectionID: ex.Sections[0].ID, Position: 1, Question: q}}, time.Now()); err != nil {
			t.Error(err)
		}
	}
	id := queueSetup(t, st, setupRequest())
	runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, setupReply())), g)
	want := "The guide's code is EX-100, and EX-100 has papers, so its rubric is locked. Nothing was set up."
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result == nil || job.Result.Added != 0 || lastMessage(t, st) != want {
		t.Fatalf("job %+v, message %q", job, lastMessage(t, st))
	}
	if exams := examsIn(t, st, "docker"); len(exams) != 1 || exams[0].Name != "Example Certification" || exams[0].Guide != nil {
		t.Fatalf("exams %+v", exams)
	}
}

// A call that fails still logs its stats: the find call that hit the $1 cap
// is the one the smoke test most needs to see.
func TestSetupJobLogsFailedCallStats(t *testing.T) {
	st := storetest.New(t)
	capped := `{"type":"result","subtype":"error_max_budget_usd","is_error":true,"total_cost_usd":1.0042,"num_turns":7,` +
		`"permission_denials":[{"tool_name":"WebFetch"}],"usage":{"server_tool_use":{"web_search_requests":5}}}`
	f := newFakeRunner(t, runner.Response{ExitCode: 1, Stdout: capped})
	g := newGuides(guideResult())
	id := queueSetup(t, st, setupRequest())
	logged := runSetup(t, st, f, g)
	if want := "setup EX-100 find: 0s, 5 searches, 1 permission denials, 7 turns, $1.0042\n"; statsLines(logged) != want {
		t.Fatalf("logged %q, want %q", logged, want)
	}
	if job, _ := st.Job(ctx, id); job.Status != "failed" || len(f.requests) != 1 || len(g.reads) != 0 {
		t.Fatalf("job %+v after %d calls and %d reads", job, len(f.requests), len(g.reads))
	}
}

// The build step's progress line counts the pages read and names their hosts
// in the order first seen.
func TestSetupJobProgress(t *testing.T) {
	st := storetest.New(t)
	page := func(rawURL string) guide.Page {
		return guide.Page{URL: rawURL, Title: "Example Associate (EX-100)", Text: "Example Associate (EX-100)"}
	}
	guidePage, examPage := page(examGuideURL), page(examPageURL)
	domain := page("https://docs.aws.amazon.com/ex/domain-1.html")
	notIt := setupReply()
	notIt.NewExams, notIt.Reply = []format.NewExam{}, "Not the guide."
	for _, c := range []struct {
		res  guide.Result
		from string
	}{
		{guide.Result{Guide: guidePage}, "1 page from docs.aws.amazon.com"},
		{guide.Result{Guide: guidePage, Pages: []guide.Page{domain}}, "2 pages from docs.aws.amazon.com"},
		{guide.Result{Guide: guidePage, Exam: &examPage, Pages: []guide.Page{domain}}, "3 pages from docs.aws.amazon.com and aws.amazon.com"},
		{guide.Result{Guide: guidePage, Exam: &examPage, Pages: []guide.Page{page("https://d1.awsstatic.com/ex/domain-1.html")}},
			"3 pages from docs.aws.amazon.com, aws.amazon.com and d1.awsstatic.com"},
	} {
		id := queueSetup(t, st, setupRequest())
		runSetup(t, st, newFakeRunner(t, findJSON(t, findReply()), setupJSON(t, notIt)), newGuides(c.res))
		if job, _ := st.Job(ctx, id); job.Progress != "Setting up EX-100: building the rubric from "+c.from+"…" {
			t.Errorf("progress %q, want it to say %q", job.Progress, c.from)
		}
	}
}

// The setup's other ends. Those Retry can't help finish the job, the rest
// fail it, and none stores anything.
func TestSetupJobOtherEnds(t *testing.T) {
	notHTTPS := findReply()
	notHTTPS.GuideURL = "http://docs.aws.amazon.com/ex/ex-100.html"
	noReason := setupReply()
	noReason.NewExams, noReason.Reply = []format.NewExam{}, " "
	longReason := setupReply()
	longReason.NewExams, longReason.Reply = []format.NewExam{}, strings.Repeat("ü", 5000)
	find, exam := findJSON(t, findReply()), setupRequest()
	for _, c := range []struct {
		name     string
		setup    *store.SetupRequest // nil: a setup job with no exam to look up
		noGuides bool
		replies  []any
		readErr  error
		reads    int
		status   string
		want     string
	}{
		{name: "topic gone", setup: &store.SetupRequest{Code: "EX-100", Topic: "terraform"},
			status: "done", want: "Topic terraform no longer exists, so nothing was set up."},
		{name: "no exam to look up", status: "failed", want: "This setup job has no exam to look up."},
		{name: "not configured", setup: &exam, noGuides: true,
			status: "failed", want: "Exam setup isn't configured, so nothing was set up."},
		{name: "guide not https", setup: &exam, replies: []any{findJSON(t, notHTTPS)},
			status: "failed", want: "Couldn't read the EX-100 guide (not an https address), so nothing was set up. Press Retry."},
		{name: "guide redirected off the list", setup: &exam, replies: []any{find}, readErr: &guide.OffListError{Host: "example.org"}, reads: 1,
			status: "done", want: "The guide I found for EX-100 is on example.org, which isn't one of the sites I can read, so nothing was set up. If it's the vendor's own site, it can be added to EXAM_SITES (see the README)."},
		{name: "build reply malformed", setup: &exam, replies: []any{find, noStructured}, reads: 1,
			status: "failed", want: chat.ErrFormat.Error()},
		{name: "not the guide, no reason given", setup: &exam, replies: []any{find, setupJSON(t, noReason)}, reads: 1,
			status: "done", want: "The pages I found weren't the official guide for EX-100, so nothing was set up."},
		{name: "not the guide, a long reason", setup: &exam, replies: []any{find, setupJSON(t, longReason)}, reads: 1,
			status: "done", want: strings.Repeat("ü", 1000)},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := storetest.New(t)
			id, err := st.CreateChatJob(ctx, "Set up", "request", store.JobRequest{Kind: store.JobSetup, Setup: c.setup})
			if err != nil {
				t.Fatal(err)
			}
			f := newFakeRunner(t, c.replies...)
			g := newGuides(guideResult())
			g.err = c.readErr
			var reader chat.GuideReader = g
			if c.noGuides {
				reader = nil
			}
			runSetup(t, st, f, reader)
			if job, _ := st.Job(ctx, id); job.Status != c.status || lastMessage(t, st) != c.want {
				t.Fatalf("job %+v, message %q; want %s with %q", job, lastMessage(t, st), c.status, c.want)
			}
			if len(f.requests) != len(c.replies) || len(g.reads) != c.reads {
				t.Fatalf("%d calls and %d reads, want %d and %d", len(f.requests), len(g.reads), len(c.replies), c.reads)
			}
			if exams := examsIn(t, st, "docker"); len(exams) != 0 {
				t.Fatalf("exams %+v", exams)
			}
		})
	}
}

func TestCallStats(t *testing.T) {
	if s, d, n := chat.CallStats(`{"num_turns":4,"permission_denials":[{}],"usage":{"server_tool_use":{"web_search_requests":3}}}`); s != 3 || d != 1 || n != 4 {
		t.Fatalf("got %d searches, %d denials, %d turns; want 3, 1, 4", s, d, n)
	}
	// CLI 2.1.327 reports searches per model, in modelUsage.
	modelUsage := `{"num_turns":6,"permission_denials":[],"usage":{"server_tool_use":{"web_search_requests":0}},` +
		`"modelUsage":{"model-a":{"webSearchRequests":3,"costUSD":0.1},"model-b":{"webSearchRequests":1}}}`
	if s, d, n := chat.CallStats(modelUsage); s != 4 || d != 0 || n != 6 {
		t.Fatalf("got %d searches, %d denials, %d turns; want 4, 0, 6", s, d, n)
	}
	if s, d, n := chat.CallStats(`{}`); s != 0 || d != 0 || n != 0 {
		t.Fatalf("got %d searches, %d denials, %d turns; want zeros", s, d, n)
	}
}
