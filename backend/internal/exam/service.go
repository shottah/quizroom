package exam

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"quizroom/internal/store"
)

// ErrWriting is a "Write paper" press while that exam's paper job is still
// queued or running.
var ErrWriting = errors.New("Claude is already writing a paper for this exam")

// paperCard is what the chat shows for a "Write paper N" press.
const paperCard = "You asked Claude to write %s paper %d: %d questions in %s."

// Service is the exam flow behind the exam pages.
type Service struct {
	St   *store.Store
	Now  func() time.Time
	Rand *rand.Rand

	mu sync.Mutex // guards Rand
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
