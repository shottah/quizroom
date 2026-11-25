package chat_test

import (
	"strings"
	"testing"
	"time"

	"quizroom/internal/chat"
	"quizroom/internal/format"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

func lookupReply(text string, l format.ExamLookup) format.Reply {
	r := reply(text)
	r.ExamLookups = []format.ExamLookup{l}
	return r
}

func TestWorkerHandsOffSetup(t *testing.T) {
	st := storetest.New(t)
	lookup := format.ExamLookup{Code: "SAA-C03", Topic: "docker", Asks: "difficulty 6–9"}
	f := newFakeRunner(t, claudeJSON(t, lookupReply("I'll look up the official SAA-C03 exam guide.", lookup)))
	acc, _ := (&chat.Service{St: st}).Send(ctx, "set up SAA-C03", store.PageContext{Page: "home"})
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if j, _ := st.Job(ctx, acc.JobID); j.Status != "done" {
		t.Fatalf("job status %q", j.Status)
	}
	h, _ := st.ChatHistory(ctx, 2)
	if len(h) != 2 {
		t.Fatalf("history %+v", h)
	}
	replyMsg, card := h[0], h[1]
	if replyMsg.Role != "assistant" || replyMsg.Text != "I'll look up the official SAA-C03 exam guide." {
		t.Fatalf("reply message %+v", replyMsg)
	}
	if card.Kind != "request" || card.Text != "You asked Claude to set up SAA-C03 from its official exam guide." || card.JobID == nil {
		t.Fatalf("card %+v", card)
	}
	next, err := st.Job(ctx, *card.JobID)
	if err != nil {
		t.Fatal(err)
	}
	want := store.SetupRequest{Code: "SAA-C03", Topic: "docker", TopicName: "", Asks: "difficulty 6–9"}
	if next.Status != "queued" || next.Request.Kind != store.JobSetup || next.Request.Setup == nil || *next.Request.Setup != want {
		t.Fatalf("setup job %+v", next)
	}
	if len(f.requests) != 1 || f.requests[0].Web {
		t.Fatalf("runner calls %+v", f.requests)
	}
}

// Only a typed message starts a setup. A press, such as the topic page's
// button or a setup's first questions, never hands one off.
func TestWorkerPressIgnoresLookup(t *testing.T) {
	st := storetest.New(t)
	lookup := format.ExamLookup{Code: "SAA-C03", Topic: "docker"}
	f := newFakeRunner(t, claudeJSON(t, lookupReply("First batch.", lookup)), claudeJSON(t, reply("Second batch.")))
	acc, err := (&chat.Service{St: st}).Generate(ctx, "docker")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if j, _ := st.Job(ctx, acc.JobID); j.Status != "done" {
		t.Fatalf("job status %q", j.Status)
	}
	if got := lastMessage(t, st); got != "First batch.\n\nSecond batch." {
		t.Fatalf("message %q", got)
	}
	if j, err := st.ClaimJob(ctx); err != nil || j != nil {
		t.Fatalf("a job was queued: %+v, %v", j, err)
	}
}

func TestWorkerSetupAlreadyPending(t *testing.T) {
	st := storetest.New(t)
	f := newFakeRunner(t, claudeJSON(t, lookupReply("Looking it up.", format.ExamLookup{Code: "saa-c03", Topic: "docker"})))
	// The chat job is queued first, so the worker claims it before the setup.
	_, _ = (&chat.Service{St: st}).Send(ctx, "set up SAA-C03", store.PageContext{Page: "home"})
	pending, err := st.CreateChatJob(ctx, "Set up", "request", store.JobRequest{Kind: store.JobSetup,
		Setup: &store.SetupRequest{Code: "SAA-C03", Topic: "docker"}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if got := lastMessage(t, st); !strings.HasSuffix(got, "saa-c03 is already being set up.") {
		t.Fatalf("message %q", got)
	}
	if got, _ := st.PendingSetupJob(ctx, "docker", "SAA-C03"); got == nil || *got != pending {
		t.Fatalf("pending setup %v, want only job %d", got, pending)
	}
	if j, _ := st.ClaimJob(ctx); j == nil || j.ID != pending {
		t.Fatalf("next job %+v, want the existing setup %d and nothing newer", j, pending)
	}
	if j, _ := st.ClaimJob(ctx); j != nil {
		t.Fatalf("an extra job was queued: %+v", j)
	}
}

func TestWorkerLookupDropped(t *testing.T) {
	st := storetest.New(t)
	f := newFakeRunner(t, claudeJSON(t, lookupReply("Looking it up.", format.ExamLookup{Code: "!", Topic: "docker"})))
	_, _ = (&chat.Service{St: st}).Send(ctx, "set up it", store.PageContext{Page: "home"})
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if got := lastMessage(t, st); !strings.Contains(got, "dropped 1: doesn't match the format") {
		t.Fatalf("message %q", got)
	}
	if j, err := st.ClaimJob(ctx); err != nil || j != nil {
		t.Fatalf("a job is queued: %+v, %v", j, err)
	}
}

func TestJobViewKindSetup(t *testing.T) {
	st := storetest.New(t)
	id, err := st.CreateChatJob(ctx, "Set up", "request", store.JobRequest{Kind: store.JobSetup,
		Setup: &store.SetupRequest{Code: "SAA-C03", Topic: "docker"}})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := (&chat.Service{St: st}).Job(ctx, id); err != nil || v.Kind != "setup" {
		t.Fatalf("view %+v, %v", v, err)
	}
}

func TestBuildPromptShowsGuide(t *testing.T) {
	st := storetest.New(t)
	rubric := func() format.NewExam {
		return format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Associate", Minutes: 130, PassMark: 720, PassScale: 1000,
			DifficultyMin: 4, DifficultyMax: 8, Sections: []format.NewExamSection{{Name: "Section A", Questions: 10, Covers: "Images"}}}
	}
	e := rubric()
	src := &format.Source{Title: "Example Associate (EX-100)", URL: "https://docs.example.com/ex-100/ex-100.html", Version: "1.1", Date: "October 29, 2026"}
	read := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e, Source: src}, read); err != nil {
		t.Fatal(err)
	}
	docker, _ := st.TopicBySlug(ctx, "docker")
	exams, _ := st.TopicExams(ctx, docker.ID)
	prompt := func() string {
		snap, err := chat.BuildSnapshot(ctx, st, store.PageContext{Page: "home"})
		if err != nil {
			t.Fatal(err)
		}
		return chat.BuildPrompt(snap, nil, "hi")
	}
	line := "  Guide: Example Associate (EX-100) (https://docs.example.com/ex-100/ex-100.html), version 1.1, October 29, 2026, read 2026-11-25"
	if p := prompt(); !strings.Contains(p, line+"\n") {
		t.Fatalf("prompt:\n%s", p)
	}
	fix := rubric()
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &fix, ReplaceExam: exams[0].ID}, read.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p := prompt(); !strings.Contains(p, line+", changed in the chat since\n") {
		t.Fatalf("prompt:\n%s", p)
	}
}

func TestSystemPromptExams(t *testing.T) {
	sys := chat.System()
	for _, want := range []string{"exam_lookups", "all six parts", "Limits: name at most 120 characters", "never ask stems to say how many to choose"} {
		if !strings.Contains(sys, want) {
			t.Fatalf("system prompt is missing %q", want)
		}
	}
	if strings.Contains(sys, "with its whole rubric from the official exam guide") {
		t.Fatal("system prompt still asks for a rubric from the guide")
	}
}
