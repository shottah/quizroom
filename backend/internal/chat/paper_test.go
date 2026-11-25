package chat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"quizroom/internal/chat"
	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/runner"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

// paperJSON is claude's output for one paper call.
func paperJSON(t *testing.T, qs ...format.Question) string {
	t.Helper()
	if qs == nil {
		qs = []format.Question{}
	}
	b, err := json.Marshal(map[string]any{"type": "result", "is_error": false, "result": "",
		"structured_output": format.PaperReply{Questions: qs}, "total_cost_usd": 0.02})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// examQ is a paper question in Docker › images, inside EX-100's range.
func examQ(stem string, kind format.Kind) format.Question {
	q := format.Question{Topic: "docker", Subtopic: "images", Kind: kind, Difficulty: 5, Stem: stem,
		Options: []format.Option{
			{Text: "right", Correct: true, Explanation: "e"},
			{Text: "wrong 1", Explanation: "e"}, {Text: "wrong 2", Explanation: "e"}, {Text: "wrong 3", Explanation: "e"},
		}}
	if kind == format.Choose {
		q.Options[1].Correct = true
		q.Options = append(q.Options, format.Option{Text: "wrong 4", Explanation: "e"})
	}
	return q
}

// The parts of EX-100: section A is 2 single-answer and 1 Choose-N question,
// section B 2 single-answer questions.
func partA(tag string) []format.Question {
	return []format.Question{examQ(tag+": A1?", format.Single), examQ(tag+": A2?", format.Single), examQ(tag+": A3?", format.Choose)}
}

func partB(tag string) []format.Question {
	return []format.Question{examQ(tag+": B1?", format.Single), examQ(tag+": B2?", format.Single)}
}

// paperExam sets up EX-100 in Docker: sections of 3 and 2 questions, one of
// them Choose-N, so 2 parts.
func paperExam(t *testing.T, st *store.Store) store.Exam {
	t.Helper()
	e := format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		Choose: 1, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario questions.",
		Sections: []format.NewExamSection{{Name: "Section A", Questions: 3, Covers: "Images and layers"}, {Name: "Section B", Questions: 2, Covers: "Compose files"}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, time.Now()); err != nil {
		t.Fatal(err)
	}
	docker, _ := st.TopicBySlug(ctx, "docker")
	exams, err := st.TopicExams(ctx, docker.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	return exams[0]
}

func writePaper(t *testing.T, st *store.Store, ex store.Exam) int64 {
	t.Helper()
	id, err := (&exam.Service{St: st}).WritePaper(ctx, ex.ID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func dockerStems(t *testing.T, st *store.Store) int {
	t.Helper()
	k, err := st.Known(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(k.StemKeys["docker"])
}

// nothingStored checks the exam has no paper and the topic no new question.
func nothingStored(t *testing.T, st *store.Store, ex store.Exam, stems int) {
	t.Helper()
	if n, _ := st.PaperCount(ctx, ex.ID); n != 0 {
		t.Fatalf("%d papers stored", n)
	}
	if n := dockerStems(t, st); n != stems {
		t.Fatalf("%d questions in Docker, want %d", n, stems)
	}
}

func TestPaperJobWritesWholePaper(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	storetest.AddQuestions(t, st, "docker", "compose", 3, 4)
	docker, _ := st.TopicBySlug(ctx, "docker")
	ratingBefore, _ := st.Rating(ctx, docker.ID)
	bankBefore, _ := st.CountQuestions(ctx, docker.ID)

	f := newFakeRunner(t, paperJSON(t, partA("one")...), paperJSON(t, partB("one")...))
	id := writePaper(t, st, ex)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}

	job, _ := st.Job(ctx, id)
	if job.Status != "done" || job.Result == nil || job.Result.Added != 5 || math.Abs(job.Result.CostUSD-0.04) > 1e-9 {
		t.Fatalf("job %+v result %+v", job, job.Result)
	}
	if job.Progress != "Writing EX-100 paper 1: part 2 of 2" {
		t.Fatalf("progress %q", job.Progress)
	}
	if got := lastMessage(t, st); got != "Paper 1 is ready: 5 questions." {
		t.Fatalf("assistant message %q", got)
	}
	papers, _ := st.ExamPapers(ctx, ex.ID)
	if len(papers) != 1 || papers[0].Number != 1 {
		t.Fatalf("papers %+v", papers)
	}
	qs, _ := st.PaperQuestions(ctx, papers[0].ID)
	if len(qs) != 5 {
		t.Fatalf("%d questions", len(qs))
	}
	for i, q := range qs {
		section := ex.Sections[0].ID
		if strings.Contains(q.Stem, ": B") {
			section = ex.Sections[1].ID
		}
		if q.Status != "held" || *q.PaperPosition != i+1 || *q.SectionID != section {
			t.Fatalf("question %d: %+v", i+1, q)
		}
	}

	if r, _ := st.Rating(ctx, docker.ID); r.Theta != ratingBefore.Theta || r.N != ratingBefore.N {
		t.Fatalf("rating %+v, was %+v", r, ratingBefore)
	}
	if n, _ := st.CountQuestions(ctx, docker.ID); n != bankBefore {
		t.Fatalf("bank %d, was %d", n, bankBefore)
	}

	if len(f.requests) != 2 {
		t.Fatalf("%d calls", len(f.requests))
	}
	for _, r := range f.requests {
		if r.Web {
			t.Fatalf("a paper call has web search: %+v", r)
		}
	}
	req := f.requests[0]
	if req.System != chat.PaperSystem() || !strings.Contains(string(req.Schema), `"choose"`) || strings.Contains(string(req.Schema), `"new_topics"`) ||
		req.Model != "sonnet" || req.TimeoutS != 600 {
		t.Fatalf("runner request %+v", req)
	}
	if !strings.Contains(req.Prompt, "Write exactly 2 single-answer questions and 1 Choose-N question for this section.") ||
		!strings.Contains(f.requests[1].Prompt, "Write exactly 2 single-answer questions for this section.") {
		t.Fatalf("prompts:\n%s\n---\n%s", req.Prompt, f.requests[1].Prompt)
	}
}

// A paper is the exam topic's, so its questions keep only that topic's
// mistake tags: a tag naming another topic's mistake is cleared, or a submit
// would record a hit on it.
func TestPaperJobKeepsOnlyTheTopicsMistakeTags(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	docker, _ := st.TopicBySlug(ctx, "docker")
	k8s, _ := st.TopicBySlug(ctx, "kubernetes")
	dockerMistakes, _ := st.Mistakes(ctx, docker.ID)
	k8sMistakes, _ := st.Mistakes(ctx, k8s.ID)
	if len(dockerMistakes) == 0 || len(k8sMistakes) == 0 {
		t.Fatalf("seeded mistakes: %d in Docker, %d in Kubernetes", len(dockerMistakes), len(k8sMistakes))
	}
	own, other := dockerMistakes[0], k8sMistakes[0]
	a := partA("one")
	a[0].Options[1].Mistake = fmt.Sprintf("m%d", own.ID)
	a[0].Options[2].Mistake = fmt.Sprintf("m%d", other.ID) // another topic's: cleared
	f := newFakeRunner(t, paperJSON(t, a...), paperJSON(t, partB("one")...))
	id := writePaper(t, st, ex)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result.Added != 5 {
		t.Fatalf("job %+v", job)
	}
	if strings.Contains(f.requests[0].Prompt, fmt.Sprintf("- m%d ", other.ID)) {
		t.Fatalf("the prompt lists another topic's mistake:\n%s", f.requests[0].Prompt)
	}
	papers, _ := st.ExamPapers(ctx, ex.ID)
	qs, _ := st.PaperQuestions(ctx, papers[0].ID)
	var tagged *store.Question
	for i := range qs {
		if qs[i].Stem == "one: A1?" {
			tagged = &qs[i]
		}
	}
	if tagged == nil {
		t.Fatalf("no question one: A1? in %+v", qs)
	}
	if got := tagged.Options[1].MistakeID; got != own.ID {
		t.Fatalf("the option tagged with the topic's mistake m%d carries m%d", own.ID, got)
	}
	if got := tagged.Options[2].MistakeID; got != 0 {
		t.Fatalf("the option tagged with another topic's mistake m%d still carries m%d", other.ID, got)
	}
	if !slices.Equal(tagged.MistakeIDs, []int64{own.ID}) {
		t.Fatalf("the question's tags %v, want only m%d", tagged.MistakeIDs, own.ID)
	}
}

func TestPaperJobAsksAgainForMissing(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	a := partA("one")
	f := newFakeRunner(t, paperJSON(t, a[0], a[2]), paperJSON(t, a[1]), paperJSON(t, partB("one")...))
	id := writePaper(t, st, ex)
	_, _ = worker(st, f).ProcessOne(ctx)

	if len(f.requests) != 3 {
		t.Fatalf("%d calls", len(f.requests))
	}
	again := f.requests[1].Prompt
	if !strings.Contains(again, "Write exactly 1 single-answer question for this section.") ||
		!strings.Contains(again, "# Already in this paper (don't repeat)\n- one: A1?\n- one: A3?\n") {
		t.Fatalf("second prompt:\n%s", again)
	}
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result.Added != 5 {
		t.Fatalf("job %+v", job)
	}
	papers, _ := st.ExamPapers(ctx, ex.ID)
	if len(papers) != 1 {
		t.Fatalf("papers %+v", papers)
	}
	if qs, _ := st.PaperQuestions(ctx, papers[0].ID); len(qs) != 5 {
		t.Fatalf("%d questions", len(qs))
	}
}

// failPaper runs a paper job whose second part comes back short three times.
func failPaper(t *testing.T, st *store.Store, ex store.Exam) int64 {
	t.Helper()
	easy := examQ("Too easy for the exam?", format.Single)
	easy.Difficulty = 2
	pickAll := examQ("Pick all that apply?", format.Multi)
	pickAll.Options[1].Correct = true
	f := newFakeRunner(t, paperJSON(t, partA("one")...), paperJSON(t), paperJSON(t, easy), paperJSON(t, pickAll))
	id := writePaper(t, st, ex)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if len(f.requests) != 4 {
		t.Fatalf("%d calls, want 1 for part 1 and 3 for part 2", len(f.requests))
	}
	return id
}

func TestPaperJobFailsWholly(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	stems := dockerStems(t, st)
	id := failPaper(t, st, ex)

	want := "Claude couldn't finish EX-100 paper 1: Section B still needed 2 questions after 3 tries, so no paper was stored. Press Retry."
	if job, _ := st.Job(ctx, id); job.Status != "failed" || job.Error != want {
		t.Fatalf("job %+v", job)
	}
	if got := lastMessage(t, st); got != want {
		t.Fatalf("assistant message %q", got)
	}
	nothingStored(t, st, ex, stems)
}

// Replies that don't match the format: one with no structured output, and
// one whose structured output isn't a paper reply.
const (
	noStructured = `{"type":"result","is_error":false,"result":"plain text"}`
	notAPaper    = `{"type":"result","is_error":false,"result":"","structured_output":{"questions":"not a list"},"total_cost_usd":0.02}`
)

func TestPaperJobAsksAgainAfterMalformedReply(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	f := newFakeRunner(t, noStructured, paperJSON(t, partA("one")...), notAPaper, paperJSON(t, partB("one")...))
	id := writePaper(t, st, ex)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if len(f.requests) != 4 {
		t.Fatalf("%d calls, want 2 for each part", len(f.requests))
	}
	if again := f.requests[1].Prompt; !strings.Contains(again, "Write exactly 2 single-answer questions and 1 Choose-N question for this section.") {
		t.Fatalf("the part is asked for again in full:\n%s", again)
	}
	if job, _ := st.Job(ctx, id); job.Status != "done" || job.Result.Added != 5 {
		t.Fatalf("job %+v", job)
	}
	papers, _ := st.ExamPapers(ctx, ex.ID)
	if len(papers) != 1 {
		t.Fatalf("papers %+v", papers)
	}
	if qs, _ := st.PaperQuestions(ctx, papers[0].ID); len(qs) != 5 {
		t.Fatalf("%d questions", len(qs))
	}
}

func TestPaperJobFailsAfterMalformedReplies(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	stems := dockerStems(t, st)
	f := newFakeRunner(t, paperJSON(t, partA("one")...), "not json", noStructured, notAPaper)
	id := writePaper(t, st, ex)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if len(f.requests) != 4 {
		t.Fatalf("%d calls, want 1 for part 1 and 3 for part 2", len(f.requests))
	}
	want := "Claude couldn't finish EX-100 paper 1: Section B still needed 2 questions after 3 tries, so no paper was stored. Press Retry."
	if job, _ := st.Job(ctx, id); job.Status != "failed" || job.Error != want {
		t.Fatalf("job %+v", job)
	}
	nothingStored(t, st, ex, stems)
}

// Anything else the runner or Claude reports isn't fixed by asking again.
func TestPaperJobFailsAtOnceOnClaudeErrors(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply any
		want  string
	}{
		{"usage limit", `{"type":"result","is_error":true,"result":"Claude usage limit reached"}`, "Claude reported an error: Claude usage limit reached"},
		{"exit", "exit:1", "Claude stopped before finishing (exit code 1), so nothing was added. Press Retry. If it keeps happening, run `make logs` in quizroom/."},
		{"not signed in", 412, chat.MsgNotSignedIn},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := storetest.New(t)
			ex := paperExam(t, st)
			stems := dockerStems(t, st)
			f := newFakeRunner(t, c.reply, paperJSON(t, partA("one")...))
			id := writePaper(t, st, ex)
			_, _ = worker(st, f).ProcessOne(ctx)
			if len(f.requests) != 1 {
				t.Fatalf("%d calls, want 1", len(f.requests))
			}
			if job, _ := st.Job(ctx, id); job.Status != "failed" || job.Error != c.want {
				t.Fatalf("job %+v", job)
			}
			nothingStored(t, st, ex, stems)
		})
	}
}

func TestPaperRetryKeepsNumbering(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	failed := failPaper(t, st, ex)

	again, err := (&chat.Service{St: st}).Retry(ctx, failed)
	if err != nil {
		t.Fatal(err)
	}
	if j, _ := st.Job(ctx, again.JobID); j.Request.Kind != store.JobPaper || j.Request.ExamID != ex.ID {
		t.Fatalf("the retry asks for the same paper: %+v", j.Request)
	}
	f := newFakeRunner(t, paperJSON(t, partA("one")...), paperJSON(t, partB("one")...))
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if !strings.Contains(f.requests[0].Prompt, "Paper 1, part 1 of 2") {
		t.Fatalf("prompt:\n%s", f.requests[0].Prompt)
	}
	papers, _ := st.ExamPapers(ctx, ex.ID)
	if len(papers) != 1 || papers[0].Number != 1 {
		t.Fatalf("papers %+v", papers)
	}
	if got := lastMessage(t, st); got != "Paper 1 is ready: 5 questions." {
		t.Fatalf("assistant message %q", got)
	}
}

func TestPaperJobInterruptedStoresNothing(t *testing.T) {
	st := storetest.New(t)
	ex := paperExam(t, st)
	stems := dockerStems(t, st)
	id := writePaper(t, st, ex)

	// A busy runner puts the job back in the queue, and part 1 goes with it.
	f := newFakeRunner(t, paperJSON(t, partA("one")...), 409)
	if ok, err := worker(st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if job, _ := st.Job(ctx, id); job.Status != "queued" || job.Progress != "" {
		t.Fatalf("a busy runner requeues the job: %+v", job)
	}
	nothingStored(t, st, ex, stems)

	// Quizroom stops while Claude is writing part 2, leaving the job running.
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	part1 := paperJSON(t, partA("one")...)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		// The server only notices the backend hang up once the body is read.
		_, _ = io.Copy(io.Discard, r.Body)
		if calls.Add(1) == 1 {
			_ = json.NewEncoder(rw).Encode(runner.Response{Stdout: part1})
			return
		}
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	w := &chat.Worker{St: st, Runner: &chat.Client{BaseURL: srv.URL}, Sleep: func(time.Duration) {}}
	_, _ = w.ProcessOne(stop)
	if job, _ := st.Job(ctx, id); job.Status != "running" || job.Progress != "Writing EX-100 paper 1: part 2 of 2" {
		t.Fatalf("job %+v", job)
	}
	if n, err := st.RecoverJobs(ctx); err != nil || n != 1 {
		t.Fatalf("recovered %d, %v", n, err)
	}
	if job, _ := st.Job(ctx, id); job.Status != "failed" || job.Error != store.RestartMessage {
		t.Fatalf("job %+v", job)
	}
	nothingStored(t, st, ex, stems)
}

func TestPaperPromptHasRubricAndStems(t *testing.T) {
	e := store.Exam{Code: "EX-100", Name: "Example Certification", Choose: 1, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario\nquestions.",
		Sections: []store.ExamSection{{ID: 7, Name: "Section A", Questions: 3, Covers: "Images and layers"}, {ID: 8, Name: "Section B", Questions: 2, Covers: "Compose files"}}}
	long := strings.Repeat("w", 120) + "TAIL?"
	c := chat.PaperCall{
		Exam: e, Topic: store.Topic{Slug: "docker", Name: "Docker"},
		Subtopics: []store.Subtopic{{Slug: "images", Name: "Images"}, {Slug: "compose", Name: "Compose"}},
		Mistakes:  []chat.MistakeContext{{Ref: "m12", Topic: "docker", Subtopic: "compose", Status: "active", Belief: "depends_on waits until a service is ready"}},
		Section:   e.Sections[1], Number: 2, Part: 3, Parts: 4, Single: 6, Choose: 2,
		Written: []string{"Which base image keeps the build small?", long},
		Earlier: []string{"A team shares a volume between two services. Which is MOST reliable?", "Earlier " + long},
	}
	p := chat.BuildPaperPrompt(c)
	headings := []string{"# Exam\n", "\n## Sections\n", "\n# This call\n", "\n# Subtopics\n", "\n# Mistakes you may tag\n",
		"\n# Already in this paper (don't repeat)\n", "\n# Earlier papers of this exam (use new scenarios)\n"}
	at := -1
	for _, h := range headings {
		i := strings.Index(p, h)
		if i <= at {
			t.Fatalf("heading %q missing or out of order:\n%s", h, p)
		}
		at = i
	}
	for _, want := range []string{
		`EX-100 "Example Certification"`, "topic docker", "A paper has 5 questions, 1 of them Choose-N", "difficulty 4–8", "Writing notes: Scenario questions.",
		"## Sections\n- Section A: 3 questions. Covers: Images and layers\n- Section B: 2 questions. Covers: Compose files\n",
		"# This call\nPaper 2, part 3 of 4: Section B.\nSection B covers: Compose files\n",
		"Write exactly 6 single-answer questions and 2 Choose-N questions for this section.",
		"# Subtopics\n- images: Images\n- compose: Compose\n",
		"# Mistakes you may tag\n- m12 [compose]: depends_on waits until a service is ready\n",
		"# Already in this paper (don't repeat)\n- Which base image keeps the build small?\n- " + strings.Repeat("w", 120) + "\n",
		"# Earlier papers of this exam (use new scenarios)\n- A team shares a volume between two services. Which is MOST reliable?\n- Earlier " + strings.Repeat("w", 112) + "\n",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "TAIL") {
		t.Fatal("stems must be cut to 120 characters")
	}

	c.Single, c.Choose = 1, 0
	if p := chat.BuildPaperPrompt(c); !strings.Contains(p, "Write exactly 1 single-answer question for this section.") {
		t.Fatalf("one single:\n%s", p)
	}
	c.Single, c.Choose = 0, 1
	if p := chat.BuildPaperPrompt(c); !strings.Contains(p, "Write exactly 1 Choose-N question for this section.") {
		t.Fatalf("one choose:\n%s", p)
	}
	c.Mistakes, c.Written, c.Earlier = nil, nil, nil
	p = chat.BuildPaperPrompt(c)
	for _, want := range []string{"# Mistakes you may tag\nNone.\n", "(don't repeat)\nNone yet.\n", "(use new scenarios)\nNone: this is the exam's first paper.\n"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, p)
		}
	}
}

func TestPaperSystemRules(t *testing.T) {
	sys := chat.PaperSystem()
	for _, want := range []string{
		"Scenario stems with the exam's qualifiers", `"MOST cost-effective"`, `"LEAST operational overhead"`,
		"One best answer",
		`Kind "single": exactly 4 options, 1 correct.`, `Kind "choose"`, "5–6 options, 2–3 correct",
		"Don't write \"(Choose two.)\" or similar in a stem; the app shows it.",
		"Options of similar length and form", `No "all of the above"`, "no trick wording",
		"An explanation for every option",
		"Difficulty within the exam's range",
		"Facts current for the exam guide, in the exam's own naming",
		"Never invent new mistakes: tag a wrong option only with a listed ID such as m12.",
		"Write new scenarios, not ones from earlier papers",
	} {
		if !strings.Contains(sys, want) {
			t.Fatalf("paper system prompt is missing %q:\n%s", want, sys)
		}
	}
	for _, chatOnly := range []string{"new_topics", "new_mistakes", "pick all that apply"} {
		if strings.Contains(sys, chatOnly) {
			t.Fatalf("paper system prompt mentions %q", chatOnly)
		}
	}
}
