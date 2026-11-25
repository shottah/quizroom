package chat_test

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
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

// debriefJSON is claude's output for one debrief call.
func debriefJSON(t *testing.T, r format.DebriefReply) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"type": "result", "is_error": false, "result": "", "structured_output": r, "total_cost_usd": 0.02})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sat is a submitted sitting of an EX-100 paper in Docker, and the debrief
// job its pressed submit queued.
type sat struct {
	st      *store.Store
	exam    store.Exam
	qs      []store.Question // the paper's, by position
	id, job int64
	trap    store.Mistake // the mistake question 2's option 1 is tagged with
}

// sit stores EX-100 with one paper and sits it, one letter per question: R
// right, W wrong, M right and marked for review, B left blank. The first half
// of the paper is Section A and the rest Section B; odd positions are in
// images and even ones in compose, and question 3 is a Choose TWO.
func sit(t *testing.T, answers string) sat {
	t.Helper()
	st := storetest.New(t)
	n := len(answers)
	a := (n + 1) / 2
	e := format.NewExam{Topic: "docker", Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000,
		Choose: 1, DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario questions.",
		Sections: []format.NewExamSection{{Name: "Section A", Questions: a, Covers: "Images and layers"}, {Name: "Section B", Questions: n - a, Covers: "Compose files"}}}
	if _, _, err := st.ApplyReply(ctx, 0, format.Clean{Exam: &e}, time.Now()); err != nil {
		t.Fatal(err)
	}
	docker, _ := st.TopicBySlug(ctx, "docker")
	exams, err := st.TopicExams(ctx, docker.ID)
	if err != nil || len(exams) != 1 {
		t.Fatalf("%v %+v", err, exams)
	}
	s := sat{st: st, exam: exams[0]}
	ms, _ := st.Mistakes(ctx, docker.ID)
	s.trap = ms[0]
	var pqs []store.PaperQuestion
	for p := 1; p <= n; p++ {
		q := examQ(fmt.Sprintf("Paper question %d: which option meets the requirements?", p), format.Single)
		if p == 3 {
			q = examQ("Paper question 3: which two options meet the requirements?", format.Choose)
		}
		if p%2 == 0 {
			q.Subtopic = "compose"
		}
		if p == 2 {
			q.Options[1].Mistake = fmt.Sprintf("m%d", s.trap.ID)
		}
		section := s.exam.Sections[0].ID
		if p > a {
			section = s.exam.Sections[1].ID
		}
		pqs = append(pqs, store.PaperQuestion{SectionID: section, Position: p, Question: q})
	}
	if _, err := st.StorePaper(ctx, s.exam.ID, 0, pqs, time.Now()); err != nil {
		t.Fatal(err)
	}
	papers, _ := st.ExamPapers(ctx, s.exam.ID)
	if s.qs, err = st.PaperQuestions(ctx, papers[0].ID); err != nil || len(s.qs) != n {
		t.Fatalf("%v: %d questions", err, len(s.qs))
	}
	svc := &exam.Service{St: st}
	started, err := svc.StartSitting(ctx, papers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	s.id = started.SittingID
	for i, c := range answers {
		right, wrong := []int{0}, []int{1}
		if i == 2 {
			right, wrong = []int{0, 1}, []int{0, 2}
		}
		var err error
		switch c {
		case 'R':
			_, err = svc.SaveAnswer(ctx, s.id, i+1, right, false)
		case 'M':
			_, err = svc.SaveAnswer(ctx, s.id, i+1, right, true)
		case 'W':
			_, err = svc.SaveAnswer(ctx, s.id, i+1, wrong, false)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Submit(ctx, s.id, false); err != nil {
		t.Fatal(err)
	}
	j, err := st.LatestDebriefJob(ctx, s.id)
	if err != nil || j == nil {
		t.Fatalf("no debrief job: %v", err)
	}
	s.job = j.ID
	return s
}

// like is a valid look-alike of the question at position p: its subtopic and
// kind, in a new stem.
func (s sat) like(p int, stem string) format.LookAlike {
	src := s.qs[p-1]
	q := examQ(stem, format.Kind(src.Kind))
	if p%2 == 0 {
		q.Subtopic = "compose"
	}
	return format.LookAlike{Mirrors: p, Question: q}
}

// likes are look-alikes of the positions given.
func (s sat) likes(positions ...int) []format.LookAlike {
	var out []format.LookAlike
	for _, p := range positions {
		out = append(out, s.like(p, fmt.Sprintf("A look-alike of question %d?", p)))
	}
	return out
}

func (s sat) view(t *testing.T) exam.SittingView {
	t.Helper()
	v, err := (&exam.Service{St: s.st}).Sitting(ctx, s.id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// lookAlikes are the sitting's look-alikes as the questions they mirror.
func (s sat) lookAlikes(t *testing.T) []int64 {
	t.Helper()
	las, err := s.st.SittingLookAlikes(ctx, s.id)
	if err != nil {
		t.Fatal(err)
	}
	out := []int64{}
	for _, q := range las {
		if q.Status != "active" || q.MirrorsID == nil {
			t.Fatalf("look-alike %+v", q)
		}
		out = append(out, *q.MirrorsID)
	}
	return out
}

// mirrored are the IDs of the paper's questions at the positions given.
func (s sat) mirrored(positions ...int) []int64 {
	out := []int64{}
	for _, p := range positions {
		out = append(out, s.qs[p-1].ID)
	}
	return out
}

func (s sat) examMistakes(t *testing.T) []store.Mistake {
	t.Helper()
	ms, err := s.st.Mistakes(ctx, s.exam.TopicID)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Mistake
	for _, m := range ms {
		if m.Source == "exam" {
			out = append(out, m)
		}
	}
	return out
}

// nothingStored checks that nothing a debrief writes is stored: no
// look-alikes, no new mistakes, no debrief text or disputes.
func (s sat) nothingStored(t *testing.T, stems int) {
	t.Helper()
	if got := s.lookAlikes(t); len(got) != 0 {
		t.Fatalf("look-alikes stored: %v", got)
	}
	if n := dockerStems(t, s.st); n != stems {
		t.Fatalf("%d questions in Docker, want %d", n, stems)
	}
	if ms := s.examMistakes(t); len(ms) != 0 {
		t.Fatalf("mistakes stored: %+v", ms)
	}
	if got, _ := s.st.Sitting(ctx, s.id); got.Debrief != "" || len(got.Disputes) != 0 {
		t.Fatalf("debrief stored: %+v", got)
	}
}

func TestDebriefJobWritesAndStores(t *testing.T) {
	s := sit(t, "RWWMB") // misses 2, 3 and 5; 4 is right, and marked
	k8s, _ := s.st.TopicBySlug(ctx, "kubernetes")
	k8sMistakes, _ := s.st.Mistakes(ctx, k8s.ID)
	la := s.likes(2, 3, 5)
	la[0].Question.Options[1].Mistake = "n1"
	la[0].Question.Options[2].Mistake = fmt.Sprintf("m%d", s.trap.ID)
	la[0].Question.Options[3].Mistake = fmt.Sprintf("m%d", k8sMistakes[0].ID) // another topic's: cleared
	r := format.DebriefReply{
		Debrief: "You read past the qualifiers.",
		NewMistakes: []format.ExamMistake{
			{Key: "n1", Question: 2, Belief: "a healthcheck alone makes depends_on wait",
				Correction: "depends_on waits for health only with condition: service_healthy"},
			// A belief already on the list is reused, so it isn't new.
			{Key: "n2", Question: 3, Belief: strings.ToUpper(s.trap.Belief), Correction: s.trap.Correction},
		},
		LookAlikes: la,
		Disputes:   []format.DisputeReply{{Question: 4, Reason: "Option C also meets the requirements."}},
	}
	f := newFakeRunner(t, debriefJSON(t, r))
	if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}

	job, _ := s.st.Job(ctx, s.job)
	if job.Status != "done" || job.Result == nil || job.Result.Added != 3 || math.Abs(job.Result.CostUSD-0.02) > 1e-9 {
		t.Fatalf("job %+v result %+v", job, job.Result)
	}
	if got, want := lastMessage(t, s.st), "Your EX-100 paper 1 debrief is ready: 3 look-alikes to drill. 1 new mistake added to your list."; got != want {
		t.Fatalf("assistant message %q, want %q", got, want)
	}
	v := s.view(t)
	if d := v.Results.Debrief; d.Status != "done" || d.Text != "You read past the qualifiers." || d.JobID == nil || *d.JobID != s.job || d.Error != "" {
		t.Fatalf("debrief %+v", d)
	}
	if v.Results.LookAlikes != 3 {
		t.Fatalf("results show %d look-alikes, want one per miss", v.Results.LookAlikes)
	}
	if got := v.Questions[3].Dispute; got != "Option C also meets the requirements." {
		t.Fatalf("question 4's dispute %q", got)
	}
	if got, want := s.lookAlikes(t), s.mirrored(2, 3, 5); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("look-alikes mirror %v, want %v", got, want)
	}

	ms := s.examMistakes(t)
	if len(ms) != 1 || ms[0].Belief != "a healthcheck alone makes depends_on wait" || ms[0].Status != "active" || ms[0].Hits != 1 ||
		ms[0].SubtopicID != s.qs[1].SubtopicID {
		t.Fatalf("new mistakes %+v", ms)
	}
	// The submit hit the trap on question 2, where the learner picked it, and
	// the debrief reuses it for question 3.
	if m, _ := s.st.Mistake(ctx, s.trap.ID); m.Hits != 2 || m.Status != "active" {
		t.Fatalf("the reused mistake gets a hit for question 3 too: %+v", m)
	}
	las, _ := s.st.SittingLookAlikes(ctx, s.id)
	if got := las[0].MistakeIDs; fmt.Sprint(got) != fmt.Sprint([]int64{ms[0].ID, s.trap.ID}) {
		t.Fatalf("question 2's look-alike is tagged %v, want the new mistake and the trap", got)
	}

	if len(f.requests) != 1 {
		t.Fatalf("%d calls", len(f.requests))
	}
	for _, r := range f.requests {
		if r.Web {
			t.Fatalf("a debrief call has web search: %+v", r)
		}
	}
	req := f.requests[0]
	if req.System != chat.DebriefSystem() || !strings.Contains(string(req.Schema), `"look_alikes"`) || !strings.Contains(string(req.Schema), `"choose"`) ||
		strings.Contains(string(req.Schema), `"new_topics"`) || req.Model != "sonnet" || req.TimeoutS != 600 {
		t.Fatalf("runner request %+v", req)
	}
	for _, want := range []string{"Write one look-alike for each of questions 2, 3, 5.", "## Question 2:", "## Question 3:", "## Question 4:", "## Question 5:",
		"- 1: Section A › images, right", fmt.Sprintf("trap m%d", s.trap.ID)} {
		if !strings.Contains(req.Prompt, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, req.Prompt)
		}
	}
	if strings.Contains(req.Prompt, "Leave debrief and disputes empty.") {
		t.Fatalf("the first call writes the debrief:\n%s", req.Prompt)
	}
}

func TestDebriefSpreadsLookAlikes(t *testing.T) {
	s := sit(t, "WWWWWWWWWWWWR") // 12 misses
	// Each call keys its new mistake n1 and tags its first look-alike with it.
	first := format.DebriefReply{Debrief: "Twelve misses.", LookAlikes: s.likes(1, 2, 3, 4, 5, 6, 7, 8, 9, 10),
		NewMistakes: []format.ExamMistake{{Key: "n1", Question: 1, Belief: "an image layer can be changed in place", Correction: "layers are read-only"}},
		Disputes:    []format.DisputeReply{{Question: 13, Reason: "Option B also works."}}}
	first.LookAlikes[0].Question.Options[1].Mistake = "n1"
	second := format.DebriefReply{Debrief: "A later call's debrief.", LookAlikes: s.likes(11, 12),
		NewMistakes: []format.ExamMistake{{Key: "n1", Question: 11, Belief: "a bind mount copies the files in", Correction: "it mounts the host path"}},
		Disputes:    []format.DisputeReply{{Question: 1, Reason: "A later call's dispute."}}}
	second.LookAlikes[0].Question.Options[1].Mistake = "n1"
	f := newFakeRunner(t, debriefJSON(t, first), debriefJSON(t, second))
	if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if len(f.requests) != 2 {
		t.Fatalf("%d calls, want 2", len(f.requests))
	}
	p1, p2 := f.requests[0].Prompt, f.requests[1].Prompt
	if !strings.Contains(p1, "Write one look-alike for each of questions 1, 2, 3, 4, 5, 6, 7, 8, 9, 10.\n") || strings.Contains(p1, "Leave debrief and disputes empty.") ||
		!strings.Contains(p1, "## Question 12:") {
		t.Fatalf("first prompt:\n%s", p1)
	}
	if !strings.Contains(p2, "Write one look-alike for each of questions 11, 12.\n") || !strings.Contains(p2, "Leave debrief and disputes empty.") {
		t.Fatalf("second prompt:\n%s", p2)
	}
	if !strings.Contains(p2, "## Question 11:") || !strings.Contains(p2, "## Question 12:") || strings.Contains(p2, "## Question 1:") ||
		!strings.Contains(p2, "- 1: Section A › images, wrong\n") || !strings.Contains(p2, "- 13: Section B › images, right\n") {
		t.Fatalf("the second call gets its own questions in full and a line for the rest:\n%s", p2)
	}

	job, _ := s.st.Job(ctx, s.job)
	if job.Status != "done" || job.Result.Added != 12 || math.Abs(job.Result.CostUSD-0.04) > 1e-9 {
		t.Fatalf("job %+v result %+v", job, job.Result)
	}
	if got := lastMessage(t, s.st); got != "Your EX-100 paper 1 debrief is ready: 12 look-alikes to drill. 2 new mistakes added to your list." {
		t.Fatalf("assistant message %q", got)
	}
	if got, want := s.lookAlikes(t), s.mirrored(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("look-alikes mirror %v, want %v", got, want)
	}
	// The two n1s are each call's own.
	byBelief := map[string]int64{}
	for _, m := range s.examMistakes(t) {
		byBelief[m.Belief] = m.ID
	}
	las, _ := s.st.SittingLookAlikes(ctx, s.id)
	if got, want := las[0].Options[1].MistakeID, byBelief["an image layer can be changed in place"]; got == 0 || got != want {
		t.Fatalf("question 1's look-alike is tagged m%d, want m%d", got, want)
	}
	if got, want := las[10].Options[1].MistakeID, byBelief["a bind mount copies the files in"]; got == 0 || got != want {
		t.Fatalf("question 11's look-alike is tagged m%d, want m%d", got, want)
	}
	stored, _ := s.st.Sitting(ctx, s.id)
	if stored.Debrief != "Twelve misses." || len(stored.Disputes) != 1 ||
		stored.Disputes[0] != (store.Dispute{Position: 13, QuestionID: s.qs[12].ID, Reason: "Option B also works."}) {
		t.Fatalf("a later call's debrief and disputes are ignored: %+v", stored)
	}
}

func TestDebriefChatLine(t *testing.T) {
	t.Run("with no misses, one call writes only the debrief", func(t *testing.T) {
		s := sit(t, "RRRRR")
		f := newFakeRunner(t, debriefJSON(t, format.DebriefReply{Debrief: "Every question right.", LookAlikes: s.likes(1)}))
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if len(f.requests) != 1 {
			t.Fatalf("%d calls", len(f.requests))
		}
		if p := f.requests[0].Prompt; !strings.Contains(p, "# Missed and marked questions\nNone.\n") || !strings.Contains(p, "Write no look-alikes and no new mistakes.\n") {
			t.Fatalf("prompt:\n%s", p)
		}
		if got := lastMessage(t, s.st); got != "Your EX-100 paper 1 debrief is ready: 0 look-alikes to drill." {
			t.Fatalf("assistant message %q", got)
		}
		if r := s.view(t).Results; r.Debrief.Status != "done" || r.Debrief.Text != "Every question right." || r.LookAlikes != 0 {
			t.Fatalf("results %+v", r)
		}
	})

	t.Run("one miss", func(t *testing.T) {
		s := sit(t, "RRRRW")
		la := s.likes(5)
		la[0].Question.Options[1].Mistake = "n1"
		f := newFakeRunner(t, debriefJSON(t, format.DebriefReply{Debrief: "One slip.", LookAlikes: la,
			NewMistakes: []format.ExamMistake{{Key: "n1", Question: 5, Belief: "an image layer can be changed in place", Correction: "layers are read-only"}}}))
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if got, want := lastMessage(t, s.st), "Your EX-100 paper 1 debrief is ready: 1 look-alike to drill. 1 new mistake added to your list."; got != want {
			t.Fatalf("assistant message %q, want %q", got, want)
		}
	})
}

// A sitting has one debrief. A debrief job for a sitting that already has its
// debrief text finishes, stores nothing and says so.
func TestDebriefOfADebriefedSitting(t *testing.T) {
	const already = "This sitting already has its debrief."
	t.Run("a retry after a restart cut the first job short", func(t *testing.T) {
		s := sit(t, "RWW") // misses 2 and 3
		// The first job stored its debrief, then a restart failed it before
		// it finished, and the learner pressed Retry.
		if j, _ := s.st.ClaimJob(ctx); j == nil || j.ID != s.job {
			t.Fatalf("claimed %+v, want job %d", j, s.job)
		}
		first, _, err := s.st.ApplyDebrief(ctx, s.id, s.job, "You read past the qualifiers.", nil,
			[]store.DebriefLookAlike{{MirrorsID: s.qs[1].ID, SubtopicID: s.qs[1].SubtopicID, Question: s.like(2, "A look-alike of question 2?").Question}}, nil, time.Now())
		if err != nil || len(first) != 1 {
			t.Fatalf("first debrief: added %d, %v", len(first), err)
		}
		if n, err := s.st.RecoverJobs(ctx); err != nil || n != 1 {
			t.Fatalf("recovered %d, %v", n, err)
		}
		retry, err := (&exam.Service{St: s.st}).RequestDebrief(ctx, s.id)
		if err != nil || retry == s.job {
			t.Fatalf("retry job %d, %v", retry, err)
		}
		stems := dockerStems(t, s.st)

		f := newFakeRunner(t, debriefJSON(t, format.DebriefReply{Debrief: "A second debrief.", LookAlikes: s.likes(2, 3)}))
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if len(f.requests) != 0 {
			t.Fatalf("%d calls to Claude for a sitting already debriefed", len(f.requests))
		}
		if job, _ := s.st.Job(ctx, retry); job.Status != "done" || job.Result == nil || job.Result.Added != 0 || job.Result.Reply != already {
			t.Fatalf("job %+v result %+v", job, job.Result)
		}
		if got := lastMessage(t, s.st); got != already {
			t.Fatalf("assistant message %q", got)
		}
		if got, _ := s.st.Sitting(ctx, s.id); got.Debrief != "You read past the qualifiers." {
			t.Fatalf("debrief %q", got.Debrief)
		}
		if got, want := s.lookAlikes(t), s.mirrored(2); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("look-alikes mirror %v, want only the first debrief's %v", got, want)
		}
		if n := dockerStems(t, s.st); n != stems {
			t.Fatalf("%d questions in Docker, want %d", n, stems)
		}
		if r := s.view(t).Results; r.Debrief.Status != "done" || r.Debrief.Text != "You read past the qualifiers." || r.LookAlikes != 1 {
			t.Fatalf("results %+v", r)
		}
	})

	t.Run("another debrief stored while Claude was writing", func(t *testing.T) {
		s := sit(t, "RWW")
		stems := dockerStems(t, s.st)
		la := s.likes(2, 3)
		la[0].Question.Options[1].Mistake = "n1"
		out := debriefJSON(t, format.DebriefReply{Debrief: "A second debrief.", LookAlikes: la,
			NewMistakes: []format.ExamMistake{{Key: "n1", Question: 2, Belief: "a healthcheck alone makes depends_on wait", Correction: "only with condition: service_healthy"}}})
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if _, _, err := s.st.ApplyDebrief(ctx, s.id, 0, "Another debrief.", nil, nil, nil, time.Now()); err != nil {
				t.Errorf("the other debrief: %v", err)
			}
			_ = json.NewEncoder(rw).Encode(runner.Response{Stdout: out})
		}))
		defer srv.Close()
		w := &chat.Worker{St: s.st, Runner: &chat.Client{BaseURL: srv.URL}, Sleep: func(time.Duration) {}}
		if ok, err := w.ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if job, _ := s.st.Job(ctx, s.job); job.Status != "done" || job.Result == nil || job.Result.Added != 0 || job.Result.Reply != already ||
			math.Abs(job.Result.CostUSD-0.02) > 1e-9 {
			t.Fatalf("job %+v result %+v", job, job.Result)
		}
		if got := lastMessage(t, s.st); got != already {
			t.Fatalf("assistant message %q", got)
		}
		if got, _ := s.st.Sitting(ctx, s.id); got.Debrief != "Another debrief." {
			t.Fatalf("debrief %q", got.Debrief)
		}
		if got := s.lookAlikes(t); len(got) != 0 {
			t.Fatalf("look-alikes stored: %v", got)
		}
		if n := dockerStems(t, s.st); n != stems {
			t.Fatalf("%d questions in Docker, want %d", n, stems)
		}
		if ms := s.examMistakes(t); len(ms) != 0 {
			t.Fatalf("mistakes stored: %+v", ms)
		}
	})
}

func TestDebriefAsksAgainForMissingLookAlike(t *testing.T) {
	t.Run("a dropped look-alike and a malformed reply are asked for again", func(t *testing.T) {
		s := sit(t, "RWWMB") // misses 2, 3 and 5
		wrongKind := s.like(3, "Single-answer, though question 3 is a Choose TWO?")
		wrongKind.Question.Kind = format.Single
		wrongKind.Question.Options = wrongKind.Question.Options[:4]
		wrongKind.Question.Options[1].Correct = false
		first := format.DebriefReply{Debrief: "Read the qualifiers.", LookAlikes: []format.LookAlike{s.like(2, "Look-alike 2?"), wrongKind, s.like(5, "Look-alike 5?")}}
		again := format.DebriefReply{Debrief: "A later call's debrief.", LookAlikes: []format.LookAlike{s.like(3, "Look-alike 3?")}}
		f := newFakeRunner(t, debriefJSON(t, first), noStructured, debriefJSON(t, again))
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if len(f.requests) != 3 {
			t.Fatalf("%d calls, want 3", len(f.requests))
		}
		for _, p := range []string{f.requests[1].Prompt, f.requests[2].Prompt} {
			if !strings.Contains(p, "Write one look-alike for question 3.\n") || !strings.Contains(p, "Leave debrief and disputes empty.") ||
				!strings.Contains(p, "## Question 3:") || strings.Contains(p, "## Question 2:") || !strings.Contains(p, "- 2: Section A › compose, wrong\n") {
				t.Fatalf("asked again:\n%s", p)
			}
		}
		if job, _ := s.st.Job(ctx, s.job); job.Status != "done" || job.Result.Added != 3 {
			t.Fatalf("job %+v", job)
		}
		if got, want := s.lookAlikes(t), s.mirrored(2, 3, 5); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("look-alikes mirror %v, want %v", got, want)
		}
		if got, _ := s.st.Sitting(ctx, s.id); got.Debrief != "Read the qualifiers." {
			t.Fatalf("debrief %q", got.Debrief)
		}
	})

	t.Run("a miss still without one after the retries is left without", func(t *testing.T) {
		s := sit(t, "RWWMB")
		f := newFakeRunner(t, debriefJSON(t, format.DebriefReply{Debrief: "Read the qualifiers.", LookAlikes: s.likes(2, 5)}),
			debriefJSON(t, format.DebriefReply{}), debriefJSON(t, format.DebriefReply{}))
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if len(f.requests) != 1+chat.DebriefRetries {
			t.Fatalf("%d calls, want %d", len(f.requests), 1+chat.DebriefRetries)
		}
		if job, _ := s.st.Job(ctx, s.job); job.Status != "done" || job.Result.Added != 2 {
			t.Fatalf("job %+v", job)
		}
		if got := lastMessage(t, s.st); got != "Your EX-100 paper 1 debrief is ready: 2 look-alikes to drill." {
			t.Fatalf("assistant message %q", got)
		}
	})
}

// A miss gets one new mistake in the whole debrief: a retry sees the earlier
// call's under its merged key, may tag with it, and can't add a second.
func TestDebriefOneMistakePerMiss(t *testing.T) {
	s := sit(t, "RWWMB") // misses 2, 3 and 5
	wrongKind := s.like(3, "Single-answer, though question 3 is a Choose TWO?")
	wrongKind.Question.Kind = format.Single
	wrongKind.Question.Options = wrongKind.Question.Options[:4]
	wrongKind.Question.Options[1].Correct = false
	wrongKind.Question.Options[2].Mistake = "n1"
	first := format.DebriefReply{Debrief: "Read the qualifiers.", LookAlikes: []format.LookAlike{s.like(2, "Look-alike 2?"), wrongKind, s.like(5, "Look-alike 5?")},
		NewMistakes: []format.ExamMistake{{Key: "n1", Question: 3, Belief: "an image layer can be changed in place", Correction: "layers are read-only"}}}
	again := s.like(3, "Look-alike 3?")
	again.Question.Options[2].Mistake = "c1:n1"
	again.Question.Options[3].Mistake = "n1"
	retry := format.DebriefReply{LookAlikes: []format.LookAlike{again},
		NewMistakes: []format.ExamMistake{{Key: "n1", Question: 3, Belief: "a layer cache survives any change", Correction: "a changed layer is rebuilt"}}}
	f := newFakeRunner(t, debriefJSON(t, first), debriefJSON(t, retry))
	if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
		t.Fatalf("ProcessOne = %v, %v", ok, err)
	}
	if len(f.requests) != 2 {
		t.Fatalf("%d calls, want 2", len(f.requests))
	}
	if p := f.requests[1].Prompt; !strings.Contains(p, "- c1:n1 [images] new in this debrief, for question 3: an image layer can be changed in place\n") {
		t.Fatalf("the retry's prompt doesn't list call 1's mistake:\n%s", p)
	}
	if p := f.requests[0].Prompt; strings.Contains(p, "new in this debrief") {
		t.Fatalf("the first call lists nothing from this debrief:\n%s", p)
	}

	ms := s.examMistakes(t)
	if len(ms) != 1 || ms[0].Belief != "an image layer can be changed in place" || ms[0].Hits != 1 || ms[0].Status != "active" {
		t.Fatalf("new mistakes %+v, want only call 1's, with its hit", ms)
	}
	if got, want := s.lookAlikes(t), s.mirrored(2, 3, 5); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("look-alikes mirror %v, want %v", got, want)
	}
	las, _ := s.st.SittingLookAlikes(ctx, s.id)
	if q := las[1]; q.Options[2].MistakeID != ms[0].ID || q.Options[3].MistakeID != 0 || fmt.Sprint(q.MistakeIDs) != fmt.Sprint([]int64{ms[0].ID}) {
		t.Fatalf("question 3's look-alike is tagged %v, want call 1's mistake only", q.MistakeIDs)
	}
	if got, want := lastMessage(t, s.st), "Your EX-100 paper 1 debrief is ready: 3 look-alikes to drill. 1 new mistake added to your list."; got != want {
		t.Fatalf("assistant message %q, want %q", got, want)
	}
}

func TestDebriefFailureStoresNothing(t *testing.T) {
	t.Run("a call fails", func(t *testing.T) {
		s := sit(t, "WWWWWWWWWWWWR")
		stems := dockerStems(t, s.st)
		first := format.DebriefReply{Debrief: "Twelve misses.", LookAlikes: s.likes(1, 2, 3, 4, 5, 6, 7, 8, 9, 10),
			NewMistakes: []format.ExamMistake{{Key: "n1", Question: 1, Belief: "an image layer is mutable", Correction: "layers are read-only"}},
			Disputes:    []format.DisputeReply{{Question: 13, Reason: "Option B also works."}}}
		f := newFakeRunner(t, debriefJSON(t, first), "exit:1")
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if len(f.requests) != 2 {
			t.Fatalf("%d calls", len(f.requests))
		}
		want := "Claude stopped before finishing (exit code 1), so nothing was added. Press Retry. If it keeps happening, run `make logs` in quizroom/."
		if job, _ := s.st.Job(ctx, s.job); job.Status != "failed" || job.Error != want {
			t.Fatalf("job %+v", job)
		}
		if got := lastMessage(t, s.st); got != want {
			t.Fatalf("assistant message %q", got)
		}
		s.nothingStored(t, stems)
		if d := s.view(t).Results.Debrief; d.Status != "failed" || d.Error != want || d.Text != "" || d.JobID == nil || *d.JobID != s.job {
			t.Fatalf("debrief %+v", d)
		}

		again, err := (&exam.Service{St: s.st}).RequestDebrief(ctx, s.id)
		if err != nil || again == s.job {
			t.Fatalf("Retry gave job %d, %v; want a new one", again, err)
		}
		if j, _ := s.st.Job(ctx, again); j.Status != "queued" || j.Request.Kind != store.JobDebrief || j.Request.SittingID != s.id {
			t.Fatalf("the retry %+v", j)
		}
		if d := s.view(t).Results.Debrief; d.Status != "queued" || d.JobID == nil || *d.JobID != again || d.Error != "" {
			t.Fatalf("debrief after Retry %+v", d)
		}
	})

	t.Run("the debrief comes back blank", func(t *testing.T) {
		s := sit(t, "RWWMB")
		stems := dockerStems(t, s.st)
		blank := debriefJSON(t, format.DebriefReply{Debrief: " \n ", LookAlikes: s.likes(2, 3, 5)})
		f := newFakeRunner(t, blank, blank, blank)
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if len(f.requests) != 1+chat.DebriefRetries {
			t.Fatalf("%d calls, want %d", len(f.requests), 1+chat.DebriefRetries)
		}
		for _, r := range f.requests[1:] {
			if strings.Contains(r.Prompt, "Leave debrief and disputes empty.") || !strings.Contains(r.Prompt, "Write no look-alikes") {
				t.Fatalf("asked again for the debrief only:\n%s", r.Prompt)
			}
		}
		want := "Claude's debrief came back empty, so nothing was stored. Press Retry."
		if job, _ := s.st.Job(ctx, s.job); job.Status != "failed" || job.Error != want {
			t.Fatalf("job %+v", job)
		}
		s.nothingStored(t, stems)
	})

	t.Run("a busy runner", func(t *testing.T) {
		s := sit(t, "WWWWWWWWWWWWR")
		stems := dockerStems(t, s.st)
		f := newFakeRunner(t, debriefJSON(t, format.DebriefReply{Debrief: "Twelve misses.", LookAlikes: s.likes(1, 2, 3, 4, 5, 6, 7, 8, 9, 10)}), 409)
		if ok, err := worker(s.st, f).ProcessOne(ctx); !ok || err != nil {
			t.Fatalf("ProcessOne = %v, %v", ok, err)
		}
		if job, _ := s.st.Job(ctx, s.job); job.Status != "queued" {
			t.Fatalf("a busy runner requeues the job: %+v", job)
		}
		s.nothingStored(t, stems)
	})
}

func TestDebriefPromptHasMissesInFull(t *testing.T) {
	right, wrong := true, false
	e := store.Exam{Code: "EX-100", Name: "Example Certification", Minutes: 130, PassMark: 720, PassScale: 1000, Choose: 1,
		DifficultyMin: 4, DifficultyMax: 8, Notes: "Scenario\nquestions.",
		Sections: []store.ExamSection{{ID: 7, Name: "Section A", Questions: 2, Covers: "Images and layers"}, {ID: 8, Name: "Section B", Questions: 2, Covers: "Compose files"}}}
	opts := func(texts ...string) []store.Option {
		var out []store.Option
		for i, text := range texts {
			out = append(out, store.Option{Text: text, Correct: i == 0, Explanation: "why " + text})
		}
		return out
	}
	missed := store.Question{ID: 12, Kind: "single", Stem: "Which option meets the requirements with the LEAST operational overhead?",
		Code: "services:\n  web: {}\n", CodeLang: "yaml", Options: opts("opt-zero", "opt-one", "opt-two", "opt-three")}
	missed.Options[1].MistakeID = 5
	marked := store.Question{ID: 13, Kind: "choose", Stem: "Which two options keep the image small?", Options: opts("lean-a", "lean-b", "fat-c", "fat-d", "fat-e")}
	marked.Options[1].Correct = true
	blank := store.Question{ID: 14, Kind: "single", Stem: "Which file starts the services?", Options: opts("compose.yaml", "Dockerfile", ".env", "Makefile")}
	plain := store.Question{ID: 11, Kind: "single", Stem: "Which command builds an image?", Options: opts("docker build", "docker run", "docker ps", "docker rm")}
	c := chat.DebriefCall{
		Exam: e, Topic: store.Topic{Slug: "docker", Name: "Docker"}, Sitting: store.Sitting{Resit: true, TimedOut: true}, Paper: 2,
		Items: []chat.DebriefItem{
			{Answer: store.SittingAnswer{Position: 1, OptionOrder: []int{0, 1, 2, 3}, Chosen: []int{0}, Correct: &right}, Question: plain, Section: "Section A", Subtopic: "images"},
			{Answer: store.SittingAnswer{Position: 2, OptionOrder: []int{2, 0, 3, 1}, Chosen: []int{1}, Correct: &wrong}, Question: missed, Section: "Section A", Subtopic: "compose"},
			{Answer: store.SittingAnswer{Position: 3, OptionOrder: []int{0, 1, 2, 3, 4}, Chosen: []int{1, 0}, Marked: true, Correct: &right}, Question: marked, Section: "Section B", Subtopic: "images"},
			{Answer: store.SittingAnswer{Position: 4, OptionOrder: []int{3, 2, 1, 0}, Chosen: []int{}, Correct: &wrong}, Question: blank, Section: "Section B", Subtopic: "compose"},
		},
		Score:       exam.Score{Right: 2, Counted: 4, Percent: 50, Sections: []exam.SectionScore{{Name: "Section A", Right: 1, Counted: 2}, {Name: "Section B", Right: 1, Counted: 2}}},
		UsedSeconds: 130*60 - 1,
		Subtopics:   []store.Subtopic{{Slug: "images", Name: "Images"}, {Slug: "compose", Name: "Compose"}},
		Mistakes:    []chat.MistakeContext{{Ref: "m5", Topic: "docker", Subtopic: "compose", Status: "active", Belief: "depends_on waits until a service is ready"}},
		Ask:         []int{2, 4}, First: true,
	}
	p := chat.BuildDebriefPrompt(c)
	headings := []string{"# Exam\n", "\n# Sitting\n", "\n## Sections\n", "\n# Subtopics\n", "\n# Mistakes\n",
		"\n# Missed and marked questions\n", "\n# Other questions\n", "\n# This call\n"}
	at := -1
	for _, h := range headings {
		i := strings.Index(p, h)
		if i <= at {
			t.Fatalf("heading %q missing or out of order:\n%s", h, p)
		}
		at = i
	}
	for _, want := range []string{
		"# Exam\nEX-100 \"Example Certification\", in topic docker.\nA paper has 4 questions, 1 of them Choose-N (multiple response), written at difficulty 4–8.\n",
		"Writing notes: Scenario questions.\n",
		"Pass mark: 720 of 1000. The guide line is about 72% right",
		"# Sitting\nPaper 2, a resit. Score: 2 of 4 right (50%). Time used: 129 of 130 minutes, and time ran out.\nVoided questions are left out.\n",
		"## Sections\n- Section A: 1 of 2 right. Covers: Images and layers\n- Section B: 1 of 2 right. Covers: Compose files\n",
		"# Subtopics\n- images: Images\n- compose: Compose\n",
		"# Mistakes\n- m5 [compose] active: depends_on waits until a service is ready\n",
		"## Question 2: Section A › compose, kind single, wrong\nWhich option meets the requirements with the LEAST operational overhead?\n```yaml\nservices:\n  web: {}\n```\n" +
			"Options, lettered as the learner saw them:\n- A (wrong): opt-two — why opt-two\n- B (correct): opt-zero — why opt-zero\n" +
			"- C (wrong): opt-three — why opt-three\n- D (wrong, trap m5): opt-one — why opt-one\nThe learner chose: D\n",
		"## Question 3: Section B › images, kind choose, right\nWhich two options keep the image small?\n" +
			"Options, lettered as the learner saw them:\n- A (correct): lean-a — why lean-a\n- B (correct): lean-b — why lean-b\n- C (wrong): fat-c — why fat-c\n" +
			"- D (wrong): fat-d — why fat-d\n- E (wrong): fat-e — why fat-e\nThe learner chose: A, B\nMarked for review.\n",
		"## Question 4: Section B › compose, kind single, wrong\n",
		"- A (wrong): Makefile — why Makefile\n- B (wrong): .env — why .env\n- C (wrong): Dockerfile — why Dockerfile\n- D (correct): compose.yaml — why compose.yaml\nThe learner left it unanswered.\n",
		"# Other questions\n- 1: Section A › images, right\n\n",
		"# This call\nWrite the debrief, and a dispute for any question whose key you think is wrong.\nWrite one look-alike for each of questions 2, 4.\nNew mistakes may only name those questions.\n",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "## Question 1:") || strings.Contains(p, "Leave debrief and disputes empty.") {
		t.Fatalf("first call:\n%s", p)
	}

	// A later call: only its own questions in full, a line for the rest, and
	// the earlier calls' new mistakes listed with their merged keys.
	c.First, c.Ask = false, []int{4}
	c.Added = []format.ExamMistake{{Key: "c1:n1", Question: 2, Belief: "the least overhead means the fewest services", Correction: "it means the least work to run"}}
	p = chat.BuildDebriefPrompt(c)
	for _, want := range []string{
		"# Mistakes\n- m5 [compose] active: depends_on waits until a service is ready\n" +
			"- c1:n1 [compose] new in this debrief, for question 2: the least overhead means the fewest services\n",
		"## Question 4: Section B › compose, kind single, wrong\n",
		"# Other questions\n- 1: Section A › images, right\n- 2: Section A › compose, wrong\n- 3: Section B › images, right\n",
		"# This call\nWrite one look-alike for question 4.\nNew mistakes may only name that question.\nLeave debrief and disputes empty.\n",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("later prompt is missing %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "## Question 2:") || strings.Contains(p, "## Question 3:") || strings.Contains(p, "Write the debrief") {
		t.Fatalf("later call:\n%s", p)
	}
	c.Mistakes = nil
	if p := chat.BuildDebriefPrompt(c); !strings.Contains(p, "# Mistakes\n- c1:n1 [compose] new in this debrief") {
		t.Fatalf("only this debrief's mistakes:\n%s", p)
	}

	// A first call with nothing to mirror, on a first sitting.
	c.First, c.Ask, c.Added, c.Sitting = true, nil, nil, store.Sitting{}
	c.UsedSeconds = 59
	p = chat.BuildDebriefPrompt(c)
	for _, want := range []string{"# Sitting\nPaper 2. Score: 2 of 4 right (50%). Time used: 0 of 130 minutes.\n", "# Mistakes\nNone yet.\n",
		"Write no look-alikes and no new mistakes.\n"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt is missing %q:\n%s", want, p)
		}
	}
}

func TestDebriefSystemRules(t *testing.T) {
	sys := chat.DebriefSystem()
	for _, want := range []string{
		"The answer key decides what is right. If you think a key is wrong, add a dispute with the question number and why; never tell the learner they were right.",
		"one new mistake per miss that a misconception explains, skipping any already listed (tag with its ID instead)",
		"exactly one look-alike for each question number asked for: the same subtopic and kind, a new scenario on the same idea",
		"Tag a look-alike's wrong options with the mistake the miss revealed",
		"Leave debrief and disputes empty",
		"the ones this debrief added in earlier calls, keyed like c1:n1",
		"That question gets no second mistake: tag with its key.",
	} {
		if !strings.Contains(sys, want) {
			t.Fatalf("debrief system prompt is missing %q:\n%s", want, sys)
		}
	}
	// What the debrief covers, in this order.
	at := -1
	for _, part := range []string{"the patterns behind the misses", "the weakest sections and subtopics", "what to study next"} {
		i := strings.Index(sys, part)
		if i <= at {
			t.Fatalf("%q missing or out of order:\n%s", part, sys)
		}
		at = i
	}
	// The writing rules are the paper calls' own, word for word.
	paper := chat.PaperSystem()
	i, j := strings.Index(paper, "## Writing rules"), strings.Index(sys, "## Writing rules")
	if i < 0 || j < 0 || paper[i:] != sys[j:] {
		t.Fatalf("the debrief must share the paper's writing rules:\n%s", sys)
	}
	for _, paperOnly := range []string{"Never invent new mistakes", "Write new scenarios, not ones from earlier papers", "new_topics", "pick all that apply"} {
		if strings.Contains(sys, paperOnly) {
			t.Fatalf("debrief system prompt says %q", paperOnly)
		}
	}
}
