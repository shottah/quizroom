package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"

	"quizroom/internal/api"
	"quizroom/internal/chat"
	"quizroom/internal/exam"
	"quizroom/internal/format"
	"quizroom/internal/quiz"
	"quizroom/internal/store"
	"quizroom/internal/store/storetest"
)

func TestOpenAPIMatchesFrontendCopy(t *testing.T) {
	got, err := api.OpenAPIJSON()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile("../../../frontend/src/api/openapi.json")
	if err != nil || !bytes.Equal(got, saved) {
		t.Fatalf("frontend types are stale: run make types (%v)", err)
	}
	if bytes.Contains(got, []byte(`"$schema"`)) {
		t.Fatal("response bodies must not carry $schema links")
	}
}

func newAPI(t *testing.T) (humatest.TestAPI, *store.Store) {
	t.Helper()
	st := storetest.New(t)
	_, tapi := humatest.New(t, api.Config())
	api.Register(tapi, api.Deps{
		Quiz: &quiz.Service{St: st}, Exam: &exam.Service{St: st}, Chat: &chat.Service{St: st}, Store: st,
		Runner: &chat.Client{BaseURL: "http://127.0.0.1:1"},
	})
	return tapi, st
}

func decode[T any](t *testing.T, body *bytes.Buffer) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body.Bytes(), &v); err != nil {
		t.Fatalf("%v: %s", err, body.String())
	}
	return v
}

func TestQuizFlowOverHTTP(t *testing.T) {
	tapi, st := newAPI(t)
	storetest.AddQuestions(t, st, "docker", "compose", 10, 2)
	resp := tapi.Post("/api/quizzes", map[string]any{"topic": "docker"})
	if resp.Code != 200 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	started := decode[quiz.Started](t, resp.Body)
	if started.Length != 10 {
		t.Fatalf("%+v", started)
	}
	path := "/api/quizzes/" + itoa(started.QuizID)
	shown := decode[quiz.Shown](t, tapi.Get(path+"/next").Body)
	if shown.Question == nil || len(shown.Question.Options) != 4 {
		t.Fatalf("%+v", shown)
	}
	resp = tapi.Post(path+"/answers", map[string]any{"position": 1, "chosen": []int{0}})
	res := decode[quiz.Result](t, resp.Body)
	if resp.Code != 200 || len(res.CorrectIDs) != 1 || !res.Correct {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	sum := decode[quiz.Summary](t, tapi.Get(path).Body)
	if sum.Answered != 1 || sum.TopicSlug != "docker" {
		t.Fatalf("%+v", sum)
	}
	if resp := tapi.Post(path+"/answers", map[string]any{"position": 2, "chosen": []int{}}); resp.Code != 404 && resp.Code != 422 {
		t.Fatalf("answering an unshown position: %d", resp.Code)
	}
	if resp := tapi.Post("/api/questions/" + itoa(shown.Question.ID) + "/flag"); resp.Code != 204 {
		t.Fatalf("flag: %d %s", resp.Code, resp.Body)
	}
}

func itoa(n int64) string { return strings.TrimSpace(string(must(json.Marshal(n)))) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestStartQuizNotEnough(t *testing.T) {
	tapi, _ := newAPI(t)
	resp := tapi.Post("/api/quizzes", map[string]any{"topic": "docker"})
	if resp.Code != 409 || !strings.Contains(resp.Body.String(), "Write 15 at your level") {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Post("/api/quizzes", map[string]any{"topic": "nope"}); resp.Code != 404 {
		t.Fatalf("unknown topic: %d", resp.Code)
	}
}

func TestTopicsEmptyState(t *testing.T) {
	tapi, _ := newAPI(t)
	resp := tapi.Get("/api/topics")
	cards := decode[[]quiz.Card](t, resp.Body)
	if resp.Code != 200 || len(cards) != 2 || !strings.Contains(resp.Body.String(), `"spark":[]`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	for _, c := range cards {
		if !c.Empty {
			t.Fatalf("%+v", c)
		}
	}
	detail := decode[quiz.Detail](t, tapi.Get("/api/topics/kubernetes").Body)
	if len(detail.Subtopics) != 10 || detail.History == nil {
		t.Fatalf("%+v", detail)
	}
	if resp := tapi.Get("/api/topics/kubernetes/summary"); resp.Code != 200 || !strings.Contains(resp.Body.String(), `"active_mistakes"`) {
		t.Fatalf("summary %d %s", resp.Code, resp.Body)
	}
}

func TestSettingsValidation(t *testing.T) {
	tapi, _ := newAPI(t)
	if resp := tapi.Put("/api/settings", map[string]any{"target": 0.5, "model": "sonnet"}); resp.Code != 422 {
		t.Fatalf("target 0.5: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Put("/api/settings", map[string]any{"target": 0.65, "model": "opus"}); resp.Code != 200 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	s := decode[store.Settings](t, tapi.Get("/api/settings").Body)
	if s != (store.Settings{Target: 0.65, Model: "opus"}) {
		t.Fatalf("%+v", s)
	}
}

func TestStatusRunnerDown(t *testing.T) {
	tapi, _ := newAPI(t)
	resp := tapi.Get("/api/status")
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), `"auth":"unreachable"`) || !strings.Contains(resp.Body.String(), `"topics":2`) {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
}

func TestAddMistakeFromMock(t *testing.T) {
	tapi, _ := newAPI(t)
	body := map[string]any{"topic": "kubernetes", "subtopic": "workloads", "belief": "A Deployment talks to the kubelet directly",
		"correction": "Controllers write desired state to the API server", "source": "mock"}
	a := decode[quiz.MistakeView](t, tapi.Post("/api/mistakes", body).Body)
	b := decode[quiz.MistakeView](t, tapi.Post("/api/mistakes", body).Body)
	if a.Status != "active" || a.ID == 0 || b.ID != a.ID || b.Hits != 1 {
		t.Fatalf("%+v %+v", a, b)
	}
	if resp := tapi.Get("/api/mistakes?topic=kubernetes"); resp.Code != 200 || len(decode[[]quiz.MistakeView](t, resp.Body)) != 8 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	bad := map[string]any{"topic": "kubernetes", "subtopic": "workloads", "belief": "x", "correction": "y", "source": "seed"}
	if resp := tapi.Post("/api/mistakes", bad); resp.Code != 422 {
		t.Fatalf("source seed: %d", resp.Code)
	}
}

func TestChatOverHTTP(t *testing.T) {
	tapi, _ := newAPI(t)
	page := map[string]any{"page": "home", "topic": "", "question_id": 0, "chosen": []int{}}
	resp := tapi.Post("/api/chat", map[string]any{"text": "quiz me on compose", "page": page})
	acc := decode[chat.Accepted](t, resp.Body)
	if resp.Code != 200 || acc.JobID == 0 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	h := decode[chat.History](t, tapi.Get("/api/chat").Body)
	if len(h.Messages) != 1 || h.PendingJob == nil || *h.PendingJob != acc.JobID {
		t.Fatalf("%+v", h)
	}
	job := decode[chat.JobView](t, tapi.Get("/api/jobs/"+itoa(acc.JobID)).Body)
	if job.Status != "queued" {
		t.Fatalf("%+v", job)
	}
	if resp := tapi.Post("/api/chat", map[string]any{"text": " ", "page": page}); resp.Code != 422 {
		t.Fatalf("blank text: %d", resp.Code)
	}
	if resp := tapi.Post("/api/topics/docker/generate"); resp.Code != 200 {
		t.Fatalf("generate: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Get("/api/jobs/999999"); resp.Code != http.StatusNotFound {
		t.Fatalf("unknown job: %d", resp.Code)
	}
}

// Final review #5: the last failed job's error shows in the status.
func TestStatusShowsLastError(t *testing.T) {
	tapi, st := newAPI(t)
	id, _ := st.CreateChatJob(context.Background(), "hi", "message", store.JobRequest{Text: "hi"})
	_ = st.FailJob(context.Background(), id, "Claude couldn't sign in. Run `make token` in quizroom/, then try again.")
	resp := tapi.Get("/api/status")
	if !strings.Contains(resp.Body.String(), `"last_error":"Claude couldn't sign in.`) {
		t.Fatalf("%s", resp.Body)
	}
}

func TestRetryOverHTTP(t *testing.T) {
	tapi, st := newAPI(t)
	ctx := context.Background()
	id, _ := st.CreateChatJob(ctx, "hi", "message", store.JobRequest{Text: "hi"})
	if resp := tapi.Post("/api/jobs/" + itoa(id) + "/retry"); resp.Code != http.StatusConflict {
		t.Fatalf("retrying a queued job: %d %s", resp.Code, resp.Body)
	}
	_, _ = st.ClaimJob(ctx)
	_ = st.FailJob(ctx, id, "Claude stopped")
	resp := tapi.Post("/api/jobs/" + itoa(id) + "/retry")
	if resp.Code != http.StatusOK {
		t.Fatalf("retrying a failed job: %d %s", resp.Code, resp.Body)
	}
	if acc := decode[chat.Accepted](t, resp.Body); acc.JobID == 0 || acc.JobID == id {
		t.Fatalf("%+v", acc)
	}
	if resp := tapi.Post("/api/jobs/999999/retry"); resp.Code != http.StatusNotFound {
		t.Fatalf("unknown job: %d", resp.Code)
	}
}

func TestStartCheckOverHTTP(t *testing.T) {
	tapi, st := newAPI(t)
	storetest.AddQuestions(t, st, "docker", "compose", 19, 2)
	if resp := tapi.Post("/api/quizzes", map[string]any{"topic": "docker", "kind": "check"}); resp.Code != http.StatusConflict ||
		!strings.Contains(resp.Body.String(), "needs 20") {
		t.Fatalf("19 available: %d %s", resp.Code, resp.Body)
	}
	storetest.AddQuestions(t, st, "docker", "compose", 26, 2)
	resp := tapi.Post("/api/quizzes", map[string]any{"topic": "docker", "kind": "check"})
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"kind":"check"`) {
		t.Fatalf("45 available: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Post("/api/quizzes", map[string]any{"topic": "docker", "kind": "exam"}); resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad kind: %d", resp.Code)
	}
	if resp := tapi.Post("/api/quizzes", map[string]any{"topic": "docker"}); resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"kind":"practice"`) {
		t.Fatalf("default kind: %d %s", resp.Code, resp.Body)
	}
}

// seedPaper stores EX-100 in Docker with one paper of two single-answer
// questions and one Choose-TWO question, and returns the exam's and the
// paper's IDs.
func seedPaper(t *testing.T, st *store.Store) (examID, paperID int64) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	e := format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		DifficultyMin: 4, DifficultyMax: 8, Sections: []format.NewExamSection{{Name: "Section A", Questions: 3, Covers: "Compose"}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, now); err != nil {
		t.Fatal(err)
	}
	topic, err := st.TopicBySlug(ctx, "docker")
	if err != nil {
		t.Fatal(err)
	}
	exams, err := st.TopicExams(ctx, topic.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	single := []format.Option{{Text: "right", Correct: true, Explanation: "why"}, {Text: "wrong 1", Explanation: "why"},
		{Text: "wrong 2", Explanation: "why"}, {Text: "wrong 3", Explanation: "why"}}
	choose := []format.Option{{Text: "right 1", Correct: true, Explanation: "why"}, {Text: "right 2", Correct: true, Explanation: "why"},
		{Text: "wrong 1", Explanation: "why"}, {Text: "wrong 2", Explanation: "why"}, {Text: "wrong 3", Explanation: "why"}}
	var pq []store.PaperQuestion
	for i := range 3 {
		q := format.Question{Topic: "docker", Subtopic: "compose", Kind: format.Single, Difficulty: 5, Options: single,
			Stem: fmt.Sprintf("Paper 1, question %d: which option meets the requirements?", i+1)}
		if i == 2 {
			q.Kind, q.Options, q.Stem = format.Choose, choose, "Paper 1, question 3: which TWO options meet the requirements? (Choose TWO.)"
		}
		pq = append(pq, store.PaperQuestion{SectionID: exams[0].Sections[0].ID, Position: i + 1, Question: q})
	}
	if _, err := st.StorePaper(ctx, exams[0].ID, 0, pq, now); err != nil {
		t.Fatal(err)
	}
	papers, err := st.ExamPapers(ctx, exams[0].ID)
	if err != nil || len(papers) != 1 {
		t.Fatalf("%v %+v", err, papers)
	}
	return exams[0].ID, papers[0].ID
}

func TestExamFlowOverHTTP(t *testing.T) {
	tapi, st := newAPI(t)
	examID, paperID := seedPaper(t, st)

	ev := decode[exam.ExamView](t, tapi.Get(fmt.Sprintf("/api/exams/%d", examID)).Body)
	if ev.Code != "EX-100" || len(ev.Papers) != 1 || ev.Papers[0].Questions != 3 || ev.Open != nil {
		t.Fatalf("%+v", ev)
	}
	resp := tapi.Post(fmt.Sprintf("/api/papers/%d/sittings", paperID))
	if resp.Code != 200 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	id := decode[exam.SittingStarted](t, resp.Body).SittingID
	sit := decode[exam.SittingView](t, tapi.Get(fmt.Sprintf("/api/sittings/%d", id)).Body)
	if sit.Submitted || sit.Results != nil || len(sit.Questions) != 3 {
		t.Fatalf("%+v", sit)
	}
	// Tick the first option shown of question 1, whichever it is.
	opt := sit.Questions[0].Options[0].ID
	resp = tapi.Put(fmt.Sprintf("/api/sittings/%d/answers/1", id), map[string]any{"chosen": []int{opt}, "marked": true})
	if saved := decode[exam.SavedAnswer](t, resp.Body); resp.Code != 200 || saved.Position != 1 || !saved.Marked || len(saved.Chosen) != 1 {
		t.Fatalf("%d %+v", resp.Code, saved)
	}
	resp = tapi.Post(fmt.Sprintf("/api/sittings/%d/submit", id), map[string]any{})
	if resp.Code != 200 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	done := decode[exam.SittingView](t, tapi.Get(fmt.Sprintf("/api/sittings/%d", id)).Body)
	if !done.Submitted || done.Results == nil || done.Results.Counted != 3 || done.Results.PassMark != 720 || len(done.Results.Sections) != 1 {
		t.Fatalf("%+v", done.Results)
	}
	if resp := tapi.Post(fmt.Sprintf("/api/sittings/%d/drill", id)); resp.Code != http.StatusConflict {
		t.Fatalf("drill with no look-alikes: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Post(fmt.Sprintf("/api/questions/%d/flag", done.Questions[0].QuestionID)); resp.Code != http.StatusNoContent {
		t.Fatalf("flag: %d %s", resp.Code, resp.Body)
	}
	ev = decode[exam.ExamView](t, tapi.Get(fmt.Sprintf("/api/exams/%d", examID)).Body)
	if ev.Papers[0].Voided != 1 {
		t.Fatalf("voided %d", ev.Papers[0].Voided)
	}
}

func TestSittingConflictsOverHTTP(t *testing.T) {
	tapi, st := newAPI(t)
	_, paperID := seedPaper(t, st)
	start := fmt.Sprintf("/api/papers/%d/sittings", paperID)
	id := decode[exam.SittingStarted](t, tapi.Post(start).Body).SittingID
	if resp := tapi.Post(start); resp.Code != http.StatusConflict {
		t.Fatalf("second sitting: %d %s", resp.Code, resp.Body)
	}
	sit := decode[exam.SittingView](t, tapi.Get(fmt.Sprintf("/api/sittings/%d", id)).Body)
	var pos int
	var ids []int
	for _, q := range sit.Questions {
		if q.Kind == "choose" {
			pos = q.Position
			for _, o := range q.Options[:3] {
				ids = append(ids, o.ID)
			}
		}
	}
	answer := fmt.Sprintf("/api/sittings/%d/answers/%d", id, pos)
	if resp := tapi.Put(answer, map[string]any{"chosen": ids, "marked": false}); resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("three ticks on Choose TWO: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Post(fmt.Sprintf("/api/sittings/%d/submit", id), map[string]any{"auto": false}); resp.Code != 200 {
		t.Fatalf("submit: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Put(answer, map[string]any{"chosen": ids[:2], "marked": false}); resp.Code != http.StatusConflict {
		t.Fatalf("answer after submitting: %d %s", resp.Code, resp.Body)
	}
}

func TestWritePaperOverHTTP(t *testing.T) {
	tapi, st := newAPI(t)
	examID, _ := seedPaper(t, st)
	path := fmt.Sprintf("/api/exams/%d/papers", examID)
	resp := tapi.Post(path)
	if resp.Code != 200 || decode[chat.Accepted](t, resp.Body).JobID == 0 {
		t.Fatalf("%d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Post(path); resp.Code != http.StatusConflict {
		t.Fatalf("second call: %d %s", resp.Code, resp.Body)
	}
	if resp := tapi.Post("/api/exams/9999/papers"); resp.Code != http.StatusNotFound {
		t.Fatalf("unknown exam: %d", resp.Code)
	}
}

func TestTopicListsExams(t *testing.T) {
	tapi, st := newAPI(t)
	examID, paperID := seedPaper(t, st)
	d := decode[quiz.Detail](t, tapi.Get("/api/topics/docker").Body)
	if len(d.Exams) != 1 || d.Exams[0].ID != examID || d.Exams[0].Code != "EX-100" || d.Exams[0].Papers != 1 ||
		d.Exams[0].LastRight != nil || d.Exams[0].LastPercent != nil {
		t.Fatalf("%+v", d.Exams)
	}
	id := decode[exam.SittingStarted](t, tapi.Post(fmt.Sprintf("/api/papers/%d/sittings", paperID)).Body).SittingID
	tapi.Post(fmt.Sprintf("/api/sittings/%d/submit", id), map[string]any{})
	d = decode[quiz.Detail](t, tapi.Get("/api/topics/docker").Body)
	x := d.Exams[0]
	if x.LastRight == nil || *x.LastRight != 0 || x.LastCounted == nil || *x.LastCounted != 3 || x.LastPercent == nil || *x.LastPercent != 0 || x.LastAt == nil {
		t.Fatalf("%+v", x)
	}
	if x.LastResit {
		t.Fatalf("a first sitting is not a resit: %+v", x)
	}
	id = decode[exam.SittingStarted](t, tapi.Post(fmt.Sprintf("/api/papers/%d/sittings", paperID)).Body).SittingID
	tapi.Post(fmt.Sprintf("/api/sittings/%d/submit", id), map[string]any{})
	if x := decode[quiz.Detail](t, tapi.Get("/api/topics/docker").Body).Exams[0]; !x.LastResit {
		t.Fatalf("a resit's row should say so: %+v", x)
	}
	if other := decode[quiz.Detail](t, tapi.Get("/api/topics/kubernetes").Body); other.Exams == nil || len(other.Exams) != 0 {
		t.Fatalf("%+v", other.Exams)
	}
}

func TestJobViewShowsKindAndProgress(t *testing.T) {
	tapi, st := newAPI(t)
	ctx := context.Background()
	examID, _ := seedPaper(t, st)
	jobID := decode[chat.Accepted](t, tapi.Post(fmt.Sprintf("/api/exams/%d/papers", examID)).Body).JobID
	if err := st.SetJobProgress(ctx, jobID, "Writing EX-100 paper 2: part 3 of 8"); err != nil {
		t.Fatal(err)
	}
	j := decode[chat.JobView](t, tapi.Get(fmt.Sprintf("/api/jobs/%d", jobID)).Body)
	if j.Kind != "paper" || j.Progress != "Writing EX-100 paper 2: part 3 of 8" {
		t.Fatalf("%+v", j)
	}
	chatID, _ := st.CreateChatJob(ctx, "hi", "message", store.JobRequest{Text: "hi"})
	if c := decode[chat.JobView](t, tapi.Get(fmt.Sprintf("/api/jobs/%d", chatID)).Body); c.Kind != "chat" || c.Progress != "" {
		t.Fatalf("%+v", c)
	}
}

func TestTopicSettlesOverdueSitting(t *testing.T) {
	st := storetest.New(t)
	now := time.Now()
	_, tapi := humatest.New(t, api.Config())
	api.Register(tapi, api.Deps{
		Quiz: &quiz.Service{St: st}, Chat: &chat.Service{St: st}, Store: st,
		Exam:   &exam.Service{St: st, Now: func() time.Time { return now }},
		Runner: &chat.Client{BaseURL: "http://127.0.0.1:1"},
	})
	_, paperID := seedPaper(t, st)
	tapi.Post(fmt.Sprintf("/api/papers/%d/sittings", paperID))
	if d := decode[quiz.Detail](t, tapi.Get("/api/topics/docker").Body); d.Exams[0].LastRight != nil {
		t.Fatalf("an open sitting has a score: %+v", d.Exams[0])
	}
	now = now.Add(130*time.Minute + exam.SaveGrace + time.Second)
	d := decode[quiz.Detail](t, tapi.Get("/api/topics/docker").Body)
	if x := d.Exams[0]; x.LastRight == nil || x.LastCounted == nil || *x.LastCounted != 3 || x.LastAt == nil {
		t.Fatalf("the timed-out sitting's score: %+v", x)
	}
}
