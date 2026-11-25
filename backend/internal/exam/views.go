package exam

import (
	"context"
	"fmt"
	"time"

	"quizroom/internal/quiz"
	"quizroom/internal/store"
)

// SittingStarted is a new sitting.
type SittingStarted struct {
	SittingID int64 `json:"sitting_id"`
}

// SavedAnswer is an answer as saved.
type SavedAnswer struct {
	Position int   `json:"position"`
	Chosen   []int `json:"chosen" doc:"the option IDs ticked, ascending; empty when the answer was cleared"`
	Marked   bool  `json:"marked" doc:"marked for review"`
}

// SittingView is a sitting. Before it's submitted it holds only what the real
// exam shows: the questions without their key, the learner's answers and
// marks, and the clock. After, it holds the results too.
type SittingView struct {
	ID        int64             `json:"id"`
	ExamID    int64             `json:"exam_id"`
	Exam      string            `json:"exam" doc:"the exam's code"`
	ExamName  string            `json:"exam_name"`
	Topic     string            `json:"topic" doc:"topic slug"`
	TopicName string            `json:"topic_name"`
	Paper     int               `json:"paper" doc:"the paper's number"`
	Minutes   int               `json:"minutes" doc:"the time limit"`
	Resit     bool              `json:"resit" doc:"the paper had been sat before"`
	Submitted bool              `json:"submitted"`
	TimedOut  bool              `json:"timed_out" doc:"submitted because time ran out, not by a press"`
	StartedAt time.Time         `json:"started_at"`
	Deadline  time.Time         `json:"deadline"`
	Now       time.Time         `json:"now" doc:"the server's clock when this was read, so time left doesn't depend on the browser's clock"`
	Questions []SittingQuestion `json:"questions" doc:"by position"`
	Results   *Results          `json:"results" doc:"the score and the debrief; null until submitted"`
}

// SittingQuestion is one question of a sitting. Section, Subtopic, Correct,
// Voided, Review and Dispute are filled only once the sitting is submitted,
// so the key never leaves the server early.
type SittingQuestion struct {
	Position   int                   `json:"position"`
	QuestionID int64                 `json:"question_id"`
	Kind       string                `json:"kind" enum:"single,choose"`
	Choose     int                   `json:"choose" doc:"how many options to pick for a Choose-N question; 0 otherwise"`
	Stem       string                `json:"stem"`
	Code       string                `json:"code"`
	CodeLang   string                `json:"code_lang"`
	Options    []quiz.ShownOption    `json:"options" doc:"in this sitting's order"`
	Chosen     []int                 `json:"chosen" doc:"the option IDs ticked"`
	Marked     bool                  `json:"marked" doc:"marked for review"`
	Section    string                `json:"section" doc:"the rubric section's name; empty until submitted"`
	Subtopic   string                `json:"subtopic" doc:"subtopic name; empty until submitted"`
	Correct    bool                  `json:"correct" doc:"false until submitted"`
	Voided     bool                  `json:"voided" doc:"flagged as wrong, so it no longer counts; false until submitted"`
	Review     []quiz.OptionFeedback `json:"review" doc:"the key, the explanations and the learner's choices, in this sitting's order; empty until submitted"`
	Dispute    string                `json:"dispute" doc:"why Claude's debrief thinks the key may be wrong, or empty"`
}

// Results is a submitted sitting's score, the guide line, and the debrief.
type Results struct {
	Right        int            `json:"right"`
	Counted      int            `json:"counted" doc:"the questions that count: the sitting's, less any voided"`
	Percent      int            `json:"percent"`
	Voided       int            `json:"voided" doc:"questions flagged as wrong since, which no longer count"`
	Sections     []SectionScore `json:"sections" doc:"in the rubric's order"`
	UsedSeconds  int            `json:"used_seconds" doc:"the time used, at most the time limit"`
	PassMark     int            `json:"pass_mark"`
	PassScale    int            `json:"pass_scale"`
	GuidePercent int            `json:"guide_percent" doc:"the pass mark as a rough raw percentage: pass mark ÷ scale"`
	Debrief      DebriefState   `json:"debrief"`
	LookAlikes   int            `json:"look_alikes" doc:"look-alike questions the debrief wrote"`
	DrillLeft    int            `json:"drill_left" doc:"look-alikes not answered yet"`
}

// debriefNone is a sitting's debrief before one has been asked for.
const debriefNone = "none"

// DebriefState is where a sitting's debrief stands: "none" until one is asked
// for, then its latest job's status.
type DebriefState struct {
	Status string `json:"status" enum:"none,queued,running,done,failed"`
	Text   string `json:"text" doc:"Claude's debrief, once done"`
	Error  string `json:"error" doc:"why the latest debrief job failed"`
	JobID  *int64 `json:"job_id" doc:"the latest debrief job, or null"`
}

// GuideView is where a looked-up rubric came from.
type GuideView struct {
	Title   string    `json:"title" doc:"the guide page's heading"`
	URL     string    `json:"url" doc:"where the app downloaded the guide page, after redirects"`
	Version string    `json:"version" doc:"the guide's version as it prints it; empty when it gives none"`
	Date    string    `json:"date" doc:"the guide's date as it prints it; empty when it gives none"`
	ReadAt  time.Time `json:"read_at" doc:"when the app read the guide"`
	Changed bool      `json:"changed" doc:"the rubric was changed in the chat after the guide was read"`
}

// ExamView is the exam page: the rubric, the papers with their sittings,
// whether a paper is being written, and the open sitting.
type ExamView struct {
	ID           int64         `json:"id"`
	Code         string        `json:"code"`
	Name         string        `json:"name"`
	Topic        string        `json:"topic" doc:"topic slug"`
	TopicName    string        `json:"topic_name"`
	Minutes      int           `json:"minutes" doc:"the time limit"`
	PassMark     int           `json:"pass_mark"`
	PassScale    int           `json:"pass_scale"`
	GuidePercent int           `json:"guide_percent" doc:"the pass mark as a rough raw percentage: pass mark ÷ scale"`
	Choose       int           `json:"choose" doc:"multiple-response questions per paper"`
	Length       int           `json:"length" doc:"questions per paper: the sections' counts added up"`
	NextPaper    int           `json:"next_paper" doc:"the number the next paper written gets"`
	Notes        string        `json:"notes" doc:"the writing notes"`
	Guide        *GuideView    `json:"guide" doc:"where the rubric came from when it was looked up; null for a rubric written in the chat"`
	Sections     []SectionView `json:"sections" doc:"in the rubric's order"`
	Locked       bool          `json:"locked" doc:"a paper exists, so the rubric can't be changed"`
	Writing      bool          `json:"writing" doc:"Claude is writing a paper for this exam now"`
	Papers       []PaperView   `json:"papers" doc:"by number"`
	Open         *OpenSitting  `json:"open" doc:"the open sitting, of this exam or another, or null"`
}

// SectionView is one section of the rubric.
type SectionView struct {
	Name      string `json:"name"`
	Questions int    `json:"questions"`
	Covers    string `json:"covers" doc:"what the section covers"`
}

// PaperView is one paper on the exam page.
type PaperView struct {
	ID        int64          `json:"id"`
	Number    int            `json:"number"`
	Questions int            `json:"questions" doc:"every question written, voided ones included"`
	Voided    int            `json:"voided" doc:"questions flagged as wrong, which no longer count"`
	Sittings  []SittingBrief `json:"sittings" doc:"newest first"`
}

// SittingBrief is one sitting of a paper in a line. The score is 0 out of 0
// until it's submitted.
type SittingBrief struct {
	ID        int64     `json:"id"`
	StartedAt time.Time `json:"started_at"`
	Submitted bool      `json:"submitted"`
	Resit     bool      `json:"resit"`
	TimedOut  bool      `json:"timed_out"`
	Right     int       `json:"right"`
	Counted   int       `json:"counted"`
	Percent   int       `json:"percent"`
}

// OpenSitting is the sitting not yet submitted, of any exam.
type OpenSitting struct {
	ID       int64     `json:"id"`
	Exam     string    `json:"exam" doc:"its exam's code"`
	Paper    int       `json:"paper" doc:"its paper's number"`
	Deadline time.Time `json:"deadline"`
}

// sittingView builds a sitting's view. Before it's submitted, nothing in it
// gives the key away.
func (s *Service) sittingView(ctx context.Context, id int64) (SittingView, error) {
	sit, err := s.St.Sitting(ctx, id)
	if err != nil {
		return SittingView{}, err
	}
	p, err := s.St.Paper(ctx, sit.PaperID)
	if err != nil {
		return SittingView{}, err
	}
	e, err := s.St.Exam(ctx, p.ExamID)
	if err != nil {
		return SittingView{}, err
	}
	t, err := s.topic(ctx, e.TopicID)
	if err != nil {
		return SittingView{}, err
	}
	answers, err := s.St.SittingAnswers(ctx, id)
	if err != nil {
		return SittingView{}, err
	}
	qs, err := s.St.PaperQuestions(ctx, p.ID)
	if err != nil {
		return SittingView{}, err
	}
	byID := questionsByID(qs)
	v := SittingView{ID: sit.ID, ExamID: e.ID, Exam: e.Code, ExamName: e.Name, Topic: t.Slug, TopicName: t.Name, Paper: p.Number,
		Minutes: e.Minutes, Resit: sit.Resit, Submitted: sit.SubmittedAt != nil, TimedOut: sit.TimedOut,
		StartedAt: sit.StartedAt, Deadline: sit.Deadline, Now: s.now(), Questions: make([]SittingQuestion, 0, len(answers))}
	for _, a := range answers {
		q, ok := byID[a.QuestionID]
		if !ok {
			return SittingView{}, fmt.Errorf("sitting %d: question %d isn't in paper %d", id, a.QuestionID, p.ID)
		}
		opts := make([]quiz.ShownOption, 0, len(a.OptionOrder))
		for _, i := range a.OptionOrder {
			opts = append(opts, quiz.ShownOption{ID: i, Text: q.Options[i].Text})
		}
		v.Questions = append(v.Questions, SittingQuestion{Position: a.Position, QuestionID: q.ID, Kind: q.Kind,
			Choose: q.Rules().ToPick(len(q.CorrectIDs())), Stem: q.Stem, Code: q.Code, CodeLang: q.CodeLang,
			Options: opts, Chosen: a.Chosen, Marked: a.Marked, Review: []quiz.OptionFeedback{}})
	}
	if sit.SubmittedAt == nil {
		return v, nil
	}

	subs, err := s.St.Subtopics(ctx, e.TopicID)
	if err != nil {
		return SittingView{}, err
	}
	subtopic := map[int64]string{}
	for _, sub := range subs {
		subtopic[sub.ID] = sub.Name
	}
	section := map[int64]string{}
	for _, sec := range e.Sections {
		section[sec.ID] = sec.Name
	}
	ms, err := s.St.Mistakes(ctx, 0) // a tag may name another topic's mistake
	if err != nil {
		return SittingView{}, err
	}
	listed := map[int64]store.Mistake{}
	for _, m := range ms {
		listed[m.ID] = m
	}
	disputes := map[int]string{}
	for _, d := range sit.Disputes {
		disputes[d.Position] = d.Reason
	}
	for i, a := range answers {
		q, sq := byID[a.QuestionID], &v.Questions[i]
		if q.SectionID != nil {
			sq.Section = section[*q.SectionID]
		}
		sq.Subtopic = subtopic[q.SubtopicID]
		sq.Correct = a.Correct != nil && *a.Correct
		sq.Voided = q.Status == statusFlagged
		sq.Review = quiz.Feedback(q, a.OptionOrder, a.Chosen, listed)
		sq.Dispute = disputes[a.Position]
	}
	job, err := s.St.LatestDebriefJob(ctx, id)
	if err != nil {
		return SittingView{}, err
	}
	lookAlikes, err := s.St.SittingLookAlikes(ctx, id)
	if err != nil {
		return SittingView{}, err
	}
	left, err := quiz.DrillIDs(ctx, s.St, lookAlikes)
	if err != nil {
		return SittingView{}, err
	}
	sc := SittingScore(e, byID, answers)
	v.Results = &Results{Right: sc.Right, Counted: sc.Counted, Percent: sc.Percent, Voided: sc.Voided, Sections: sc.Sections,
		UsedSeconds: UsedSeconds(sit), PassMark: e.PassMark, PassScale: e.PassScale, GuidePercent: GuidePercent(e.PassMark, e.PassScale),
		Debrief: debriefState(job, sit.Debrief), LookAlikes: len(lookAlikes), DrillLeft: len(left)}
	return v, nil
}

// examView builds the exam page.
func (s *Service) examView(ctx context.Context, id int64) (ExamView, error) {
	e, err := s.St.Exam(ctx, id)
	if err != nil {
		return ExamView{}, err
	}
	t, err := s.topic(ctx, e.TopicID)
	if err != nil {
		return ExamView{}, err
	}
	v := ExamView{ID: e.ID, Code: e.Code, Name: e.Name, Topic: t.Slug, TopicName: t.Name, Minutes: e.Minutes,
		PassMark: e.PassMark, PassScale: e.PassScale, GuidePercent: GuidePercent(e.PassMark, e.PassScale), Choose: e.Choose,
		Notes: e.Notes, Sections: make([]SectionView, 0, len(e.Sections)), Papers: []PaperView{}}
	if g := e.Guide; g != nil {
		v.Guide = &GuideView{Title: g.Title, URL: g.URL, Version: g.Version, Date: g.Date, ReadAt: g.ReadAt, Changed: g.Changed}
	}
	for _, sec := range e.Sections {
		v.Length += sec.Questions
		v.Sections = append(v.Sections, SectionView{Name: sec.Name, Questions: sec.Questions, Covers: sec.Covers})
	}
	papers, err := s.St.ExamPapers(ctx, id)
	if err != nil {
		return ExamView{}, err
	}
	for _, p := range papers {
		pv, err := s.paperView(ctx, e, p)
		if err != nil {
			return ExamView{}, err
		}
		v.Papers = append(v.Papers, pv)
	}
	v.Locked = len(papers) > 0
	count, err := s.St.PaperCount(ctx, id)
	if err != nil {
		return ExamView{}, err
	}
	v.NextPaper = count + 1
	writing, err := s.St.PendingPaperJob(ctx, id)
	if err != nil {
		return ExamView{}, err
	}
	v.Writing = writing != nil
	if v.Open, err = s.openSitting(ctx); err != nil {
		return ExamView{}, err
	}
	return v, nil
}

// paperView is one paper of exam e with its sittings, each scored as the
// paper's questions stand now.
func (s *Service) paperView(ctx context.Context, e store.Exam, p store.Paper) (PaperView, error) {
	qs, err := s.St.PaperQuestions(ctx, p.ID)
	if err != nil {
		return PaperView{}, err
	}
	pv := PaperView{ID: p.ID, Number: p.Number, Questions: len(qs), Sittings: []SittingBrief{}}
	for _, q := range qs {
		if q.Status == statusFlagged {
			pv.Voided++
		}
	}
	sittings, err := s.St.PaperSittings(ctx, p.ID)
	if err != nil {
		return PaperView{}, err
	}
	byID := questionsByID(qs)
	for _, sit := range sittings {
		b := SittingBrief{ID: sit.ID, StartedAt: sit.StartedAt, Submitted: sit.SubmittedAt != nil, Resit: sit.Resit, TimedOut: sit.TimedOut}
		if b.Submitted {
			answers, err := s.St.SittingAnswers(ctx, sit.ID)
			if err != nil {
				return PaperView{}, err
			}
			sc := SittingScore(e, byID, answers)
			b.Right, b.Counted, b.Percent = sc.Right, sc.Counted, sc.Percent
		}
		pv.Sittings = append(pv.Sittings, b)
	}
	return pv, nil
}

// openSitting is the open sitting, of any exam, or nil.
func (s *Service) openSitting(ctx context.Context) (*OpenSitting, error) {
	open, err := s.St.OpenSitting(ctx)
	if err != nil || open == nil {
		return nil, err
	}
	p, err := s.St.Paper(ctx, open.PaperID)
	if err != nil {
		return nil, err
	}
	e, err := s.St.Exam(ctx, p.ExamID)
	if err != nil {
		return nil, err
	}
	return &OpenSitting{ID: open.ID, Exam: e.Code, Paper: p.Number, Deadline: open.Deadline}, nil
}

// topic returns the topic with this ID.
func (s *Service) topic(ctx context.Context, id int64) (store.Topic, error) {
	tops, err := s.St.Topics(ctx)
	if err != nil {
		return store.Topic{}, err
	}
	for _, t := range tops {
		if t.ID == id {
			return t, nil
		}
	}
	return store.Topic{}, store.ErrNotFound
}

func questionsByID(qs []store.Question) map[int64]store.Question {
	out := make(map[int64]store.Question, len(qs))
	for _, q := range qs {
		out[q.ID] = q
	}
	return out
}

// SittingScore tallies a sitting's answers by exam e's sections; qs are the
// paper's questions by ID. It reads each question's status as it is now, so a
// question flagged since the sitting is voided in every sitting of its paper.
// No score is stored.
func SittingScore(e store.Exam, qs map[int64]store.Question, answers []store.SittingAnswer) Score {
	names := make([]string, len(e.Sections))
	index := map[int64]int{}
	for i, sec := range e.Sections {
		names[i], index[sec.ID] = sec.Name, i
	}
	scored := make([]Scored, len(answers))
	for i, a := range answers {
		q := qs[a.QuestionID]
		section := -1
		if q.SectionID != nil {
			if j, ok := index[*q.SectionID]; ok {
				section = j
			}
		}
		scored[i] = Scored{Section: section, Correct: a.Correct != nil && *a.Correct, Voided: q.Status == statusFlagged}
	}
	return Tally(scored, names)
}

// UsedSeconds is the time a submitted sitting used, at most its time limit: a
// sitting submitted after its deadline, in the save grace or settled later,
// used all of it.
func UsedSeconds(sit store.Sitting) int {
	end := *sit.SubmittedAt
	if end.After(sit.Deadline) {
		end = sit.Deadline
	}
	return int(end.Sub(sit.StartedAt) / time.Second)
}

// debriefState is a sitting's debrief: none without a job, otherwise the
// latest job's status, with its error when it failed.
func debriefState(j *store.Job, text string) DebriefState {
	if j == nil {
		return DebriefState{Status: debriefNone, Text: text}
	}
	d := DebriefState{Status: j.Status, Text: text, JobID: &j.ID}
	if j.Status == "failed" {
		d.Error = j.Error
	}
	return d
}
