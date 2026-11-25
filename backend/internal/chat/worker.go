package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"quizroom/internal/format"
	"quizroom/internal/runner"
	"quizroom/internal/store"
)

// User-facing failure messages.
const (
	MsgNotSignedIn = "Claude isn't signed in, so nothing was sent. Run `make token` in quizroom/ (it restarts the runner), then press Retry."
	MsgAuthFailed  = "Claude couldn't sign in with the saved credential (%s), so nothing was sent. Run `make token` in quizroom/, then press Retry."
	MsgUnavailable = "Can't reach Claude's runner (a container in the Quizroom stack). Run `make doctor` in quizroom/, then press Retry."
	FollowupNew    = "Write 15 more questions for %s, spread across difficulties 1–6, different from the ones you just wrote."

	SetupCard       = "You asked Claude to set up %s from its official exam guide."
	msgSetupPending = "%s is already being set up."
)

// Worker processes jobs one at a time: chat messages and button presses, exam
// papers, the debriefs of exam sittings, and exam setups.
type Worker struct {
	St     *store.Store
	Runner *Client
	Guides GuideReader // downloads exam guides for setup jobs
	Poll   time.Duration
	Sleep  func(time.Duration)
}

func (w *Worker) sleep(d time.Duration) {
	if w.Sleep != nil {
		w.Sleep(d)
		return
	}
	time.Sleep(d)
}

// Run fails jobs a restart interrupted, then processes jobs until ctx ends.
func (w *Worker) Run(ctx context.Context) {
	if n, err := w.St.RecoverJobs(ctx); err != nil {
		log.Printf("recover jobs: %v", err)
	} else if n > 0 {
		log.Printf("failed %d jobs interrupted by a restart", n)
	}
	poll := w.Poll
	if poll == 0 {
		poll = time.Second
	}
	for ctx.Err() == nil {
		did, err := w.ProcessOne(ctx)
		if err != nil {
			log.Printf("chat job: %v", err)
		}
		if !did {
			select {
			case <-ctx.Done():
			case <-time.After(poll):
			}
		}
	}
}

// authError is a credential Claude rejected: expired, revoked or mistyped.
type authError struct{ detail string }

func (e authError) Error() string { return fmt.Sprintf(MsgAuthFailed, e.detail) }

var authHints = []string{"invalid api key", "oauth", "authentication", "unauthorized", "not logged in",
	"please run /login", "401", "invalid x-api-key", "credential"}

func looksLikeAuth(msg string) bool {
	m := strings.ToLower(msg)
	for _, h := range authHints {
		if strings.Contains(m, h) {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(line) > 200 {
		line = line[:200]
	}
	return line
}

type exitError struct{ code int }

func (e exitError) Error() string {
	return fmt.Sprintf("Claude stopped before finishing (exit code %d), so nothing was added. Press Retry. If it keeps happening, run `make logs` in quizroom/.", e.code)
}

func userMessage(err error) string {
	var ce ClaudeError
	var ee exitError
	switch {
	case errors.Is(err, ErrNotSignedIn):
		return MsgNotSignedIn
	case errors.Is(err, ErrUnavailable):
		return MsgUnavailable
	case errors.As(err, &ce) && looksLikeAuth(ce.Message):
		return authError{detail: firstLine(ce.Message)}.Error()
	case errors.Is(err, ErrFormat), errors.As(err, &ce), errors.As(err, &ee):
		return err.Error()
	}
	return "Something went wrong: " + err.Error()
}

type callResult struct {
	reply    string
	added    []store.Question
	dropped  []format.Dropped
	topic    *format.NewTopic
	mistakes []format.NewMistake
	exam     *format.NewExam    // the exam stored by this call, if any
	replaced bool               // exam corrected an existing rubric
	lookup   *format.ExamLookup // an exam the chat handed off to a setup job
	cost     float64
}

// ProcessOne claims and processes one job. It returns false when there was none.
func (w *Worker) ProcessOne(ctx context.Context) (bool, error) {
	job, err := w.St.ClaimJob(ctx)
	if err != nil || job == nil {
		return false, err
	}
	switch job.Request.Kind {
	case store.JobPaper:
		return true, w.paper(ctx, job)
	case store.JobDebrief:
		return true, w.debrief(ctx, job)
	case store.JobSetup:
		return true, w.setup(ctx, job)
	}
	history, err := w.St.ChatHistoryBefore(ctx, job.ID, 10)
	if err != nil {
		return true, w.St.FailJob(ctx, job.ID, userMessage(err))
	}
	first, err := w.call(ctx, job, history, job.Request.Text)
	if errors.Is(err, ErrBusy) {
		return true, w.requeue(ctx, job.ID)
	}
	if err != nil {
		return true, w.St.FailJob(ctx, job.ID, userMessage(err))
	}
	results := []callResult{first}

	followup := job.Request.Followup
	if followup == "" && first.topic != nil {
		followup = fmt.Sprintf(FollowupNew, first.topic.Name)
	}
	var secondErr error
	if followup != "" {
		history = append(history,
			store.ChatMessage{Role: "user", Text: job.Request.Text},
			store.ChatMessage{Role: "assistant", Text: first.reply})
		second, err := w.call(ctx, job, history, followup)
		if err != nil {
			secondErr = err
		} else {
			results = append(results, second)
		}
	}
	text, res, err := w.compose(ctx, results, secondErr)
	if err != nil {
		return true, w.St.FailJob(ctx, job.ID, userMessage(err))
	}
	var next *store.NextJob
	// Only a typed message hands an exam off. A press, such as the topic page's
	// button or a setup's first questions, never does.
	if l := results[0].lookup; l != nil && !job.Request.Generate {
		pending, err := w.St.PendingSetupJob(ctx, l.Topic, l.Code)
		if err != nil {
			return true, w.St.FailJob(ctx, job.ID, userMessage(err))
		}
		if pending != nil {
			note := "\n" + fmt.Sprintf(msgSetupPending, l.Code)
			text += note
			res.Reply += note
		} else {
			next = &store.NextJob{Card: fmt.Sprintf(SetupCard, l.Code), Request: store.JobRequest{Kind: store.JobSetup,
				Setup: &store.SetupRequest{Code: l.Code, Topic: l.Topic, TopicName: l.TopicName, Asks: l.Asks}}}
		}
	}
	_, err = w.St.FinishJobThen(ctx, job.ID, res, text, next)
	return true, err
}

// requeue puts a job back in the queue because the runner was busy, then
// waits a little before the next claim.
func (w *Worker) requeue(ctx context.Context, id int64) error {
	if err := w.St.RequeueJob(ctx, id); err != nil {
		return err
	}
	w.sleep(5 * time.Second)
	return nil
}

// run makes one Claude call with no tools: runCall with only the system
// prompt, the prompt and the schema. It returns stdout only when the call
// succeeded.
func (w *Worker) run(ctx context.Context, system, prompt string, schema []byte) (string, error) {
	stdout, err := w.runCall(ctx, runner.Request{System: system, Prompt: prompt, Schema: schema})
	if err != nil {
		return "", err
	}
	return stdout, nil
}

// runCall makes one Claude call through the runner, for any kind of job, with
// the learner's model and the default timeout filled in. It returns claude's
// stdout whenever the runner returned one, a failed call's included, so its
// stats can be logged; the error is nil only when the call exited cleanly with
// a structured reply. A busy runner is ErrBusy; a failed run, a rejected
// credential or output without a structured reply is an error the chat can
// show.
func (w *Worker) runCall(ctx context.Context, r runner.Request) (string, error) {
	settings, err := w.St.Settings(ctx)
	if err != nil {
		return "", err
	}
	r.Model, r.TimeoutS = settings.Model, runner.DefaultTimeoutS
	resp, err := w.Runner.Call(ctx, r)
	if err != nil {
		return "", err
	}
	_, _, perr := ParseStructured[json.RawMessage](resp.Stdout)
	if resp.ExitCode != 0 {
		var ce ClaudeError
		if errors.As(perr, &ce) {
			return resp.Stdout, ce
		}
		if looksLikeAuth(resp.Stderr) {
			return resp.Stdout, ClaudeError{Message: firstLine(resp.Stderr)}
		}
		return resp.Stdout, exitError{resp.ExitCode}
	}
	return resp.Stdout, perr
}

func (w *Worker) call(ctx context.Context, job *store.Job, history []store.ChatMessage, text string) (callResult, error) {
	snap, err := BuildSnapshot(ctx, w.St, job.Request.Page)
	if err != nil {
		return callResult{}, err
	}
	schema, err := format.ReplySchema()
	if err != nil {
		return callResult{}, err
	}
	stdout, err := w.run(ctx, System(), BuildPrompt(snap, history, text), schema)
	if err != nil {
		return callResult{}, err
	}
	reply, cost, err := ParseOutput(stdout)
	if err != nil {
		return callResult{}, err
	}
	known, err := w.St.Known(ctx)
	if err != nil {
		return callResult{}, err
	}
	clean := format.Validate(reply, known)
	added, dropped, err := w.St.ApplyReply(ctx, job.ID, clean, time.Now().UTC())
	if err != nil {
		return callResult{}, err
	}
	res := callResult{reply: strings.TrimSpace(clean.Reply), added: added, dropped: append(clean.Dropped, dropped...),
		topic: clean.Topic, mistakes: clean.Mistakes, lookup: clean.Lookup, cost: cost}
	if e := clean.Exam; e != nil {
		stored := true
		for _, d := range dropped {
			stored = stored && d.What != "exam: "+e.Code
		}
		if stored {
			res.exam, res.replaced = e, clean.ReplaceExam != 0
		}
	}
	return res, nil
}

func (w *Worker) compose(ctx context.Context, results []callResult, secondErr error) (string, store.JobResult, error) {
	tops, err := w.St.Topics(ctx)
	if err != nil {
		return "", store.JobResult{}, err
	}
	topics := map[int64]string{}
	topicBySlug := map[string]string{}
	subtopics := map[int64]string{}
	for _, t := range tops {
		topics[t.ID], topicBySlug[t.Slug] = t.Name, t.Name
		subs, err := w.St.Subtopics(ctx, t.ID)
		if err != nil {
			return "", store.JobResult{}, err
		}
		for _, s := range subs {
			subtopics[s.ID] = s.Name
		}
	}
	var replies, lines []string
	var added []store.Question
	var dropped []format.Dropped
	res := store.JobResult{Dropped: []string{}}
	for _, r := range results {
		if r.reply != "" {
			replies = append(replies, r.reply)
		}
		if r.topic != nil {
			lines = append(lines, fmt.Sprintf("Created topic %s with %d subtopics.", r.topic.Name, len(r.topic.Subtopics)))
		}
		if e := r.exam; e != nil {
			lines = append(lines, examLine(e, topicBySlug[e.Topic], r.replaced))
		}
		for _, m := range r.mistakes {
			if m.FromUser {
				lines = append(lines, fmt.Sprintf("Added mistake: “%s”.", m.Belief))
			}
		}
		added = append(added, r.added...)
		dropped = append(dropped, r.dropped...)
		res.CostUSD += r.cost
	}
	if s := Summarize(added, topics, subtopics, dropped); s != "" {
		lines = append(lines, s)
	}
	if secondErr != nil {
		lines = append(lines, "The second batch didn't finish: "+userMessage(secondErr))
	}
	res.Added = len(added)
	for _, d := range dropped {
		res.Dropped = append(res.Dropped, d.What+": "+d.Reason)
	}
	text := strings.Join(replies, "\n\n")
	if len(lines) > 0 {
		if text != "" {
			text += "\n\n"
		}
		text += strings.Join(lines, "\n")
	}
	if text == "" {
		text = "Done."
	}
	res.Reply = text
	return text, res, nil
}

// examLine is the "Set up exam …" or "Updated the … rubric" line for a stored exam.
func examLine(e *format.NewExam, topicName string, replaced bool) string {
	n := 0
	for _, sec := range e.Sections {
		n += sec.Questions
	}
	sections := fmt.Sprintf("%d sections", len(e.Sections))
	if len(e.Sections) == 1 {
		sections = "1 section"
	}
	if replaced {
		return fmt.Sprintf("Updated the %s rubric: %s, %d questions a paper.", e.Code, sections, n)
	}
	return fmt.Sprintf("Set up exam %s in %s: %s, %d questions a paper.", e.Code, topicName, sections, n)
}

// Summarize is the "Added …" line shown under Claude's reply.
func Summarize(added []store.Question, topics, subtopics map[int64]string, dropped []format.Dropped) string {
	if len(added) == 0 && len(dropped) == 0 {
		return ""
	}
	noun := "questions"
	if len(added) == 1 {
		noun = "question"
	}
	line := fmt.Sprintf("Added %d %s", len(added), noun)
	if len(added) > 0 {
		oneTopic, oneSub := true, true
		for _, q := range added[1:] {
			oneTopic = oneTopic && q.TopicID == added[0].TopicID
			oneSub = oneSub && q.SubtopicID == added[0].SubtopicID
		}
		switch {
		case oneTopic && oneSub:
			line += fmt.Sprintf(" to %s › %s", topics[added[0].TopicID], subtopics[added[0].SubtopicID])
		case oneTopic:
			line += " to " + topics[added[0].TopicID]
		}
	}
	if len(dropped) > 0 {
		var reasons []string
		seen := map[string]bool{}
		for _, d := range dropped {
			if !seen[d.Reason] {
				seen[d.Reason] = true
				reasons = append(reasons, d.Reason)
			}
		}
		line += fmt.Sprintf("; dropped %d: %s", len(dropped), strings.Join(reasons, "; "))
	}
	return line + "."
}
