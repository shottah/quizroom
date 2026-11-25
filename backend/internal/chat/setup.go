package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strings"
	"time"

	"quizroom/internal/format"
	"quizroom/internal/guide"
	"quizroom/internal/runner"
	"quizroom/internal/store"
)

// GuideReader downloads exam guides; *guide.Fetcher is the real one.
type GuideReader interface {
	Allowed(raw string) error
	SiteList() []string
	Read(ctx context.Context, code, guideURL, examURL string) (guide.Result, error)
}

// The setup job's progress lines and messages.
const (
	setupFinding   = "Setting up %s: searching for its exam guide…"
	setupReading   = "Setting up %s: reading its guide on %s…"     // the guide URL's host
	setupBuilding  = "Setting up %s: building the rubric from %s…" // pagesFrom
	msgNoGuide     = "I couldn't find an official exam guide for %s on the exam vendors' sites I can read, so nothing was set up."
	msgNoGuideNext = "You can write its rubric in the chat. If its guide is on another site, that site can be added to EXAM_SITES (see the README)."
	msgGuidePDF    = "The official guide for %s is a PDF, which I can't read yet, so nothing was set up. You can write its rubric in the chat."
	msgOffList     = "The guide I found for %s is on %s, which isn't one of the sites I can read, so nothing was set up. If it's the vendor's own site, it can be added to EXAM_SITES (see the README)."
	msgNotGuide    = "The pages I found weren't the official guide for %s, so nothing was set up."
	msgGuideRead   = "Couldn't read the %s guide (%v), so nothing was set up. Press Retry."
	msgSetupCheck  = "Claude's %s rubric failed a check (%s), so nothing was set up. Press Retry."
	msgSetupLocked = "%s has papers, so its rubric is locked. Nothing was looked up."
	msgNoTopic     = "Topic %s no longer exists, so nothing was set up."
	msgRenamed     = "The guide's code is %s, not %s, so the exam is stored as %s."
	msgChosen      = "Not in the guide, so Claude chose: %s."

	msgGuideCodeLocked = "The guide's code is %s, and %s has papers, so its rubric is locked. Nothing was set up."
	msgNotConfigured   = "Exam setup isn't configured, so nothing was set up."
	msgNoExamAsked     = "This setup job has no exam to look up."

	untitledGuide = "the official guide" // the title of a guide page that has none
	maxNotIt      = 1000                 // runes shown of the build call's reply when it returns no exam
)

// setup sets up an exam from its official guide. A find call, the only call
// with web search, names the guide's address; Guides downloads the guide from
// a listed site; and a build call with no tools turns its text into the
// rubric. The rubric is checked against that text before the new topic (when
// the setup creates one), the exam and the guide it came from are stored, and
// a new topic's first questions are queued after the reply.
//
// A setup that Retry can't help (its exam, or the one the guide names, locked;
// its topic gone; no guide on the listed sites; a PDF; or pages that aren't the
// guide) finishes saying why. A busy runner requeues the job to start again,
// and anything else fails it. Either way nothing is stored.
func (w *Worker) setup(ctx context.Context, job *store.Job) error {
	fail := func(err error) error { return w.St.FailJob(ctx, job.ID, userMessage(err)) }
	failWith := func(msg string) error { return w.St.FailJob(ctx, job.ID, msg) }
	finish := func(text string, cost float64) error {
		return w.St.FinishJob(ctx, job.ID, store.JobResult{Dropped: []string{}, CostUSD: cost, Reply: text}, text)
	}
	s := job.Request.Setup
	switch {
	case w.Guides == nil:
		return failWith(msgNotConfigured)
	case s == nil:
		return failWith(msgNoExamAsked)
	}
	code, now := s.Code, time.Now().UTC()
	known, err := w.St.Known(ctx)
	if err != nil {
		return fail(err)
	}
	// A topic created since the hand-off counts as existing.
	_, exists := known.Subtopics[s.Topic]
	if !exists && s.TopicName == "" {
		return finish(fmt.Sprintf(msgNoTopic, s.Topic), 0)
	}
	if e, ok := known.Exams[s.Topic][strings.ToLower(code)]; ok && e.Papers > 0 {
		return finish(fmt.Sprintf(msgSetupLocked, e.Code), 0)
	}
	findSchema, err := format.FindSchema()
	if err != nil {
		return fail(err)
	}
	buildSchema, err := format.SetupSchema()
	if err != nil {
		return fail(err)
	}

	// Find the guide.
	if err := w.St.SetJobProgress(ctx, job.ID, fmt.Sprintf(setupFinding, code)); err != nil {
		return fail(err)
	}
	found, cost, err := setupStep[format.FindReply](ctx, w, code, "find", runner.Request{System: FindSystem(),
		Prompt: BuildFindPrompt(code, now, w.Guides.SiteList()), Schema: findSchema, Web: true})
	if errors.Is(err, ErrBusy) {
		return w.requeue(ctx, job.ID)
	}
	if err != nil {
		return fail(err)
	}
	guideURL, examURL := strings.TrimSpace(found.GuideURL), strings.TrimSpace(found.ExamURL)
	if guideURL == "" {
		lines := []string{fmt.Sprintf(msgNoGuide, code)}
		if note := cut(found.Note, format.MaxFindNote); note != "" {
			lines = append(lines, note)
		}
		return finish(strings.Join(append(lines, msgNoGuideNext), "\n"), cost)
	}
	var off *guide.OffListError
	switch err := w.Guides.Allowed(guideURL); {
	case errors.As(err, &off):
		return finish(fmt.Sprintf(msgOffList, code, off.Host), cost)
	case err != nil:
		return failWith(fmt.Sprintf(msgGuideRead, code, err))
	}
	if w.Guides.Allowed(examURL) != nil {
		examURL = ""
	}

	// Read it.
	if err := w.St.SetJobProgress(ctx, job.ID, fmt.Sprintf(setupReading, code, hostOf(guideURL))); err != nil {
		return fail(err)
	}
	res, err := w.Guides.Read(ctx, code, guideURL, examURL)
	var pdf *guide.PDFError
	switch {
	case errors.As(err, &pdf):
		return finish(fmt.Sprintf(msgGuidePDF, code), cost)
	case errors.As(err, &off):
		return finish(fmt.Sprintf(msgOffList, code, off.Host), cost)
	case err != nil:
		return failWith(fmt.Sprintf(msgGuideRead, code, err))
	}

	// Build the rubric.
	c := SetupCall{Code: code, Asks: s.Asks, TopicSlug: s.Topic, TopicName: s.TopicName, NewTopic: !exists,
		Today: now, Pages: res.All(), Skipped: res.Skipped}
	if exists {
		if err := w.existingTopic(ctx, &c); err != nil {
			return fail(err)
		}
	}
	if err := w.St.SetJobProgress(ctx, job.ID, fmt.Sprintf(setupBuilding, code, pagesFrom(c.Pages))); err != nil {
		return fail(err)
	}
	reply, buildCost, err := setupStep[format.SetupReply](ctx, w, code, "build",
		runner.Request{System: SetupSystem(), Prompt: BuildSetupPrompt(c), Schema: buildSchema})
	if errors.Is(err, ErrBusy) {
		return w.requeue(ctx, job.ID)
	}
	if err != nil {
		return fail(err)
	}
	cost += buildCost

	// Check it against the pages, and store it. The guide page's title comes
	// from a site the app doesn't control, so it is cut before it is stored or
	// shown, and a page with none is "the official guide".
	title := cut(res.Guide.Title, format.MaxExamText)
	if title == "" {
		title = untitledGuide
	}
	ask := format.SetupAsk{Code: code, Topic: s.Topic, Text: SetupText(c.Pages), Title: title, URL: res.Guide.URL}
	if c.NewTopic {
		ask.TopicName = s.TopicName
	}
	sc, reason := format.ValidateSetup(reply, ask, known)
	if sc.Locked {
		// The guide's code isn't the one asked for, and its exam has papers.
		guideCode := reply.NewExams[0].Code
		return finish(fmt.Sprintf(msgGuideCodeLocked, guideCode, guideCode), cost)
	}
	if reason != "" {
		return failWith(fmt.Sprintf(msgSetupCheck, code, reason))
	}
	if sc.Clean.Exam == nil {
		// The reply is Claude's, from pages the app doesn't control: cut it.
		text := cut(sc.Clean.Reply, maxNotIt)
		if text == "" {
			text = fmt.Sprintf(msgNotGuide, code)
		}
		return finish(text, cost)
	}
	_, dropped, err := w.St.ApplyReply(ctx, job.ID, sc.Clean, now)
	if err != nil {
		return fail(err)
	}
	if len(dropped) > 0 {
		// Only the lock drops a checked rubric: a paper written since the job
		// read what's known.
		return finish(fmt.Sprintf(msgGuideCodeLocked, sc.Clean.Exam.Code, sc.Clean.Exam.Code), cost)
	}

	// A new topic gets its first questions the usual way, queued after the reply.
	var next *store.NextJob
	if t := sc.Clean.Topic; t != nil {
		topic, err := w.St.TopicBySlug(ctx, t.Slug)
		if err != nil {
			return fail(err)
		}
		req, card := firstRequest(topic)
		next = &store.NextJob{Card: card, Request: req}
	}
	text := setupText(sc, c)
	_, err = w.St.FinishJobThen(ctx, job.ID, store.JobResult{Added: 1, Dropped: []string{}, CostUSD: cost, Reply: text}, text, next)
	return err
}

// setupStep makes one of a setup's calls and reads its reply as a T. Whenever
// the runner returned claude's output, a failed call's included, it logs the
// call's time, searches, permission denials, turns and cost.
func setupStep[T any](ctx context.Context, w *Worker, code, step string, r runner.Request) (T, float64, error) {
	start := time.Now()
	stdout, err := w.runCall(ctx, r)
	reply, cost, perr := ParseStructured[T](stdout)
	if stdout != "" {
		searches, denials, turns := CallStats(stdout)
		log.Printf("setup %s %s: %v, %d searches, %d permission denials, %d turns, $%.4f",
			code, step, time.Since(start).Round(100*time.Millisecond), searches, denials, turns, cost)
	}
	if err != nil {
		var zero T
		return zero, 0, err
	}
	return reply, cost, perr
}

// existingTopic fills in what the build call is told about an existing topic:
// its name, its subtopics and the codes of its other exams.
func (w *Worker) existingTopic(ctx context.Context, c *SetupCall) error {
	t, err := w.St.TopicBySlug(ctx, c.TopicSlug)
	if err != nil {
		return err
	}
	c.TopicName = t.Name
	if c.Subtopics, err = w.St.Subtopics(ctx, t.ID); err != nil {
		return err
	}
	exams, err := w.St.TopicExams(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, e := range exams {
		if !strings.EqualFold(e.Code, c.Code) {
			c.ExamCodes = append(c.ExamCodes, e.Code)
		}
	}
	return nil
}

// setupText is a stored setup's message: the topic it created, the exam, its
// code when the guide's differs, the guide it came from, and the values
// Claude chose.
func setupText(sc format.SetupClean, c SetupCall) string {
	var lines []string
	if t := sc.Clean.Topic; t != nil {
		lines = append(lines, fmt.Sprintf("Created topic %s with %d subtopics.", t.Name, len(t.Subtopics)))
	}
	e := sc.Clean.Exam
	lines = append(lines, examLine(e, c.TopicName, sc.Clean.ReplaceExam != 0))
	if sc.Renamed {
		lines = append(lines, fmt.Sprintf(msgRenamed, e.Code, c.Code, e.Code))
	}
	lines = append(lines, guideLine(sc.Clean.Source))
	if len(sc.Chosen) > 0 {
		chosen := strings.Join(sc.Chosen, ", ")
		line := fmt.Sprintf(msgChosen, chosen)
		if strings.HasSuffix(chosen, "…") {
			line = strings.TrimSuffix(line, ".") // no "…."
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// guideLine is "From <title> on <host>, version <v> (<date>).", leaving out
// the version and the date when the guide gives none.
func guideLine(src *format.Source) string {
	line := fmt.Sprintf("From %s on %s", src.Title, hostOf(src.URL))
	if src.Version != "" {
		line += ", version " + src.Version
	}
	if src.Date != "" {
		line += " (" + src.Date + ")"
	}
	return line + "."
}

// pagesFrom is "11 pages from docs.aws.amazon.com and aws.amazon.com": how
// many pages were read, and their hosts in the order first seen.
func pagesFrom(pages []guide.Page) string {
	var hosts []string
	for _, p := range pages {
		if h := hostOf(p.URL); !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	from := strings.Join(hosts, ", ")
	if n := len(hosts); n > 1 {
		from = strings.Join(hosts[:n-1], ", ") + " and " + hosts[n-1]
	}
	return count(len(pages), "page") + " from " + from
}

// hostOf is the hostname in raw, or "" when raw isn't a URL.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
