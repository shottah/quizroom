package exam

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"quizroom/internal/mistakes"
	"quizroom/internal/quiz"
	"quizroom/internal/store"
)

// ErrWriting is a "Write paper" press while that exam's paper job is still
// queued or running.
var ErrWriting = errors.New("Claude is already writing a paper for this exam")

// SaveGrace is how long after the deadline a save already on its way still
// counts. A submit after it is a timeout, and a sitting still open after it is
// settled as one.
const SaveGrace = 3 * time.Second

// ErrTimeUp is a save after the deadline and its grace.
var ErrTimeUp = errors.New("time's up: this sitting has ended")

// ErrSubmitted is a change to a sitting that has been submitted.
var ErrSubmitted = store.ErrSittingClosed

// ErrNotSubmitted is a debrief asked for while the sitting is still open.
var ErrNotSubmitted = errors.New("submit the sitting first")

// paperCard is what the chat shows for a "Write paper N" press.
const paperCard = "You asked Claude to write %s paper %d: %d questions in %s."

// debriefCard is what the chat shows for a press that asks Claude for a
// sitting's debrief: Submit, "Get Claude's debrief" or its Retry.
const debriefCard = "You asked Claude to debrief %s paper %d."

// Question statuses: a paper's questions are held until a sitting misses
// them, and a flagged one is voided.
const (
	statusHeld    = "held"
	statusFlagged = "flagged"
)

// Service is the exam flow behind the exam pages. Now defaults to the UTC
// wall clock.
type Service struct {
	St   *store.Store
	Now  func() time.Time
	Rand *rand.Rand

	mu sync.Mutex // guards Rand
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s *Service) withRand(f func(r *rand.Rand)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Rand == nil {
		s.Rand = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0x51))
	}
	f(s.Rand)
}

// WritePaper queues one job that writes the exam's next paper whole, shown in
// the chat as a request card. It returns ErrWriting while a paper job for the
// exam is queued or running.
func (s *Service) WritePaper(ctx context.Context, examID int64) (jobID int64, err error) {
	e, err := s.St.Exam(ctx, examID)
	if err != nil {
		return 0, err
	}
	pending, err := s.St.PendingPaperJob(ctx, examID)
	if err != nil {
		return 0, err
	}
	if pending != nil {
		return 0, ErrWriting
	}
	papers, err := s.St.PaperCount(ctx, examID)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, sec := range e.Sections {
		total += sec.Questions
	}
	sections := fmt.Sprintf("%d sections", len(e.Sections))
	if len(e.Sections) == 1 {
		sections = "1 section"
	}
	card := fmt.Sprintf(paperCard, e.Code, papers+1, total, sections)
	return s.St.CreateChatJob(ctx, card, "request", store.JobRequest{Kind: store.JobPaper, ExamID: examID})
}

// Exam is the exam page, after settling overdue sittings.
func (s *Service) Exam(ctx context.Context, id int64) (ExamView, error) {
	if err := s.settle(ctx); err != nil {
		return ExamView{}, err
	}
	return s.examView(ctx, id)
}

// StartSitting starts a sitting of a paper: one answer per question not
// voided, at positions 1..M in paper order, each with its options shuffled,
// and a deadline the exam's time limit from now. It settles overdue sittings
// first, so an abandoned sitting never blocks a new one. Another open sitting
// gives store.ErrSittingOpen.
func (s *Service) StartSitting(ctx context.Context, paperID int64) (SittingStarted, error) {
	if err := s.settle(ctx); err != nil {
		return SittingStarted{}, err
	}
	p, err := s.St.Paper(ctx, paperID)
	if err != nil {
		return SittingStarted{}, err
	}
	e, err := s.St.Exam(ctx, p.ExamID)
	if err != nil {
		return SittingStarted{}, err
	}
	qs, err := s.St.PaperQuestions(ctx, paperID)
	if err != nil {
		return SittingStarted{}, err
	}
	var answers []store.SittingAnswer
	s.withRand(func(rng *rand.Rand) {
		for _, q := range qs {
			if q.Status == statusFlagged {
				continue
			}
			answers = append(answers, store.SittingAnswer{Position: len(answers) + 1, QuestionID: q.ID, OptionOrder: rng.Perm(len(q.Options))})
		}
	})
	now := s.now()
	sit, err := s.St.CreateSitting(ctx, paperID, now, now.Add(time.Duration(e.Minutes)*time.Minute), answers)
	if err != nil {
		return SittingStarted{}, err
	}
	return SittingStarted{SittingID: sit.ID}, nil
}

// Sitting is a sitting's view, after settling overdue sittings: without the
// key until it's submitted, with the results after.
func (s *Service) Sitting(ctx context.Context, id int64) (SittingView, error) {
	if err := s.settle(ctx); err != nil {
		return SittingView{}, err
	}
	return s.sittingView(ctx, id)
}

// SaveAnswer saves a choice and a review mark on an open sitting; an empty
// choice clears the answer. A submitted sitting gives ErrSubmitted, a save
// more than SaveGrace after the deadline ErrTimeUp, and a choice the question
// doesn't allow quiz.ErrBadChoice.
func (s *Service) SaveAnswer(ctx context.Context, id int64, position int, chosen []int, marked bool) (SavedAnswer, error) {
	sit, err := s.St.Sitting(ctx, id)
	if err != nil {
		return SavedAnswer{}, err
	}
	if sit.SubmittedAt != nil {
		return SavedAnswer{}, ErrSubmitted
	}
	now := s.now()
	if now.After(sit.Deadline.Add(SaveGrace)) {
		return SavedAnswer{}, ErrTimeUp
	}
	answers, err := s.St.SittingAnswers(ctx, id)
	if err != nil {
		return SavedAnswer{}, err
	}
	i := slices.IndexFunc(answers, func(a store.SittingAnswer) bool { return a.Position == position })
	if i < 0 {
		return SavedAnswer{}, store.ErrNotFound
	}
	q, err := s.St.Question(ctx, answers[i].QuestionID)
	if err != nil {
		return SavedAnswer{}, err
	}
	sorted, err := quiz.CheckChoice(q, chosen, true)
	if err != nil {
		return SavedAnswer{}, err
	}
	a, err := s.St.SaveSittingAnswer(ctx, id, position, sorted, marked, now)
	if err != nil {
		return SavedAnswer{}, err
	}
	return SavedAnswer{Position: a.Position, Chosen: a.Chosen, Marked: a.Marked}, nil
}

// Submit scores a sitting from the key and returns its results. It's a
// timeout when auto (the browser's clock ran out) or when it comes more than
// SaveGrace after the deadline, and a timeout queues no debrief; a pressed
// submit queues one. Submitting twice returns the first result.
func (s *Service) Submit(ctx context.Context, id int64, auto bool) (SittingView, error) {
	sit, err := s.St.Sitting(ctx, id)
	if err != nil {
		return SittingView{}, err
	}
	if err := s.submit(ctx, sit, auto || s.now().After(sit.Deadline.Add(SaveGrace))); err != nil {
		return SittingView{}, err
	}
	return s.sittingView(ctx, id)
}

// RequestDebrief asks Claude for a submitted sitting's debrief: the "Get
// Claude's debrief" press after a timeout, and Retry after a failed debrief.
// The latest debrief job is returned while it's queued or running and once
// it's done; with none, or a failed one, a new job is queued with a chat card.
// It settles overdue sittings first, as a read does; a sitting still open
// gives ErrNotSubmitted.
func (s *Service) RequestDebrief(ctx context.Context, sittingID int64) (jobID int64, err error) {
	if err := s.settle(ctx); err != nil {
		return 0, err
	}
	sit, err := s.St.Sitting(ctx, sittingID)
	if err != nil {
		return 0, err
	}
	if sit.SubmittedAt == nil {
		return 0, ErrNotSubmitted
	}
	job, err := s.St.LatestDebriefJob(ctx, sittingID)
	if err != nil {
		return 0, err
	}
	if job != nil && job.Status != "failed" {
		return job.ID, nil
	}
	p, err := s.St.Paper(ctx, sit.PaperID)
	if err != nil {
		return 0, err
	}
	e, err := s.St.Exam(ctx, p.ExamID)
	if err != nil {
		return 0, err
	}
	return s.St.CreateChatJob(ctx, fmt.Sprintf(debriefCard, e.Code, p.Number), "request",
		store.JobRequest{Kind: store.JobDebrief, SittingID: sittingID})
}

// settle submits every sitting still open SaveGrace after its deadline, as a
// timeout.
func (s *Service) settle(ctx context.Context) error {
	ids, err := s.St.OverdueSittings(ctx, s.now().Add(-SaveGrace))
	if err != nil {
		return err
	}
	for _, id := range ids {
		sit, err := s.St.Sitting(ctx, id)
		if err != nil {
			return err
		}
		if err := s.submit(ctx, sit, true); err != nil {
			return err
		}
	}
	return nil
}

// submit submits an open sitting now; one already submitted is left as it is.
func (s *Service) submit(ctx context.Context, sit store.Sitting, timedOut bool) error {
	p, err := s.St.Paper(ctx, sit.PaperID)
	if err != nil {
		return err
	}
	e, err := s.St.Exam(ctx, p.ExamID)
	if err != nil {
		return err
	}
	now := s.now()
	card := fmt.Sprintf(debriefCard, e.Code, p.Number)
	_, err = s.St.SubmitSitting(ctx, sit.ID, now, timedOut, func(st store.SubmitState) (store.SubmitUpdate, error) {
		return scoreSitting(st, now, timedOut, card), nil
	})
	return err
}

// scoreSitting is what a submit changes, answer by answer in position order.
// A voided question is skipped. Otherwise the answer is right when its sorted
// choice is the key, so an unanswered one is wrong. Each mistake tagged on a
// chosen wrong option gets a hit, once per answer. A right answer moves on
// each of its question's mistakes that was due when the sitting started, as
// in a skill check, except on a resit, which like a repeat question clears
// nothing. Mistake states carry from one answer to the next, as practice's
// per-answer loads do. A wrong held question joins the bank. A submit that
// isn't a timeout queues the debrief, with card as its chat card. Ratings are
// never touched.
func scoreSitting(st store.SubmitState, now time.Time, timedOut bool, card string) store.SubmitUpdate {
	upd := store.SubmitUpdate{Correct: map[int64]bool{}}
	states := map[int64]mistakes.State{}
	for id, m := range st.Mistakes {
		states[id] = m.State()
	}
	change := func(answerID, mistakeID int64, next mistakes.State, kind mistakes.EventKind) {
		states[mistakeID] = next
		upd.Changes = append(upd.Changes, store.SittingMistakeChange{AnswerID: answerID,
			Change: store.MistakeChange{ID: mistakeID, State: next, Event: kind}})
	}
	for _, a := range st.Answers {
		q, ok := st.Questions[a.QuestionID]
		if !ok || q.Status == statusFlagged {
			continue
		}
		chosen := slices.Clone(a.Chosen)
		slices.Sort(chosen)
		correct := slices.Equal(chosen, q.CorrectIDs())
		upd.Correct[a.ID] = correct
		hit := map[int64]bool{}
		for _, i := range chosen {
			if i < 0 || i >= len(q.Options) {
				continue
			}
			if o := q.Options[i]; !o.Correct && o.MistakeID != 0 && !hit[o.MistakeID] {
				hit[o.MistakeID] = true
				change(a.ID, o.MistakeID, mistakes.Hit(now), mistakes.HitEvent)
			}
		}
		if correct && !st.Sitting.Resit {
			for _, id := range q.MistakeIDs {
				if cur, ok := states[id]; ok && mistakes.IsDue(cur, st.Sitting.StartedAt) {
					change(a.ID, id, mistakes.Advance(cur, now), mistakes.ClearEvent)
				}
			}
		}
		if !correct && q.Status == statusHeld {
			upd.Release = append(upd.Release, q.ID)
		}
	}
	if !timedOut {
		upd.Debrief = &store.JobRequest{Kind: store.JobDebrief, SittingID: st.Sitting.ID}
		upd.DebriefCard = card
	}
	return upd
}
