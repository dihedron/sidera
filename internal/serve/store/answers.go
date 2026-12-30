package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// RunQuestion is what a course asks a person (.specs/sidera-approve.md §4).
// The run ends to wait for the reply.
type RunQuestion struct {
	Step         string    `json:"step"` // names it within its run
	Message      string    `json:"message"`
	SecondPerson bool      `json:"second_person"`
	Asked        time.Time `json:"asked"`
	Until        time.Time `json:"until"`
}

// RunReply is what a person said to a RunQuestion.
type RunReply struct {
	Step    string    `json:"step"`
	Yes     bool      `json:"yes"`
	By      int64     `json:"by"`
	Name    string    `json:"name"`
	Comment string    `json:"comment"`
	At      time.Time `json:"at"`
	// Second: By never asked for the run.
	Second bool `json:"second"`
}

// MaxComment is how long the comment of a reply may be, in characters.
const MaxComment = 1000

// The answers to a reply that a caller tells apart.
var (
	ErrNotAsked = errors.New("the run does not wait with this question any more")
	ErrOwnRun   = fmt.Errorf("%w: the question wants another person than the one who asked for the run", ErrDenied)
)

// askedFor tells whether a person asked for the run, or resumed it: then they
// are no second person.
func (r *Run) askedFor(person int64) bool {
	return r.AskedBy == person || slices.Contains(r.Askers, person)
}

// mayAnswer is nil if somebody may answer the question of a run, given what
// they hold. They have to see the run too: the role approver on a project
// alone does not show it.
func (r *Run) mayAnswer(grants []Grant, person int64, o Object) error {
	if !Allow(grants, See, o) || !Allow(grants, Approve, o) {
		return fmt.Errorf("%w: to answer for %s", ErrDenied, o)
	}
	if r.Question != nil && r.Question.SecondPerson && r.askedFor(person) {
		return ErrOwnRun
	}
	return nil
}

// CanAnswer tells whether the actor may answer the question that the run waits
// with.
func (s *Store) CanAnswer(ctx context.Context, account string, by Actor, r *Run) (bool, error) {
	if r.State != Waiting || by.program {
		return false, nil
	}
	o, err := s.objectOf(ctx, account, r)
	if err != nil {
		return false, err
	}
	grants, err := s.Grants(ctx, account, by.ID)
	return err == nil && r.mayAnswer(grants, by.ID, o) == nil, err
}

// WaitingFor counts the runs whose question the actor may answer, among the
// latest thousand that wait.
func (s *Store) WaitingFor(ctx context.Context, account string, by Actor) (n int, err error) {
	runs, err := s.Runs(ctx, account, by, RunFilter{State: Waiting, Limit: 1000})
	if err != nil {
		return 0, err
	}
	if len(runs) == 0 || by.program {
		return 0, nil
	}
	grants, err := s.Grants(ctx, account, by.ID)
	if err != nil {
		return 0, err
	}
	voyages, err := s.Voyages(ctx, account, by)
	if err != nil {
		return 0, err
	}
	of := map[int64]Object{}
	for _, v := range voyages {
		of[v.ID] = v.object()
	}
	for _, r := range runs {
		o := Account
		if r.VoyageID != nil {
			o = of[*r.VoyageID]
		}
		if r.mayAnswer(grants, by.ID, o) == nil {
			n++
		}
	}
	return n, nil
}

// Answer replies to the question that a run waits with, and puts the run back
// in the queue. step says which question the person saw: one that is no longer
// open is ErrNotAsked.
func (s *Store) Answer(ctx context.Context, account string, by Actor, id int64, step string, yes bool, comment string) error {
	if comment = strings.TrimSpace(clean(comment)); utf8.RuneCountInString(comment) > MaxComment {
		return fmt.Errorf("the comment has more than %d characters", MaxComment)
	}
	r, err := s.Run(ctx, account, by, id)
	if err != nil {
		return err
	}
	if r.Question == nil {
		return ErrNotAsked
	}
	o, err := s.objectOf(ctx, account, r)
	if err != nil {
		return err
	}
	what, on := "refuse", fmt.Sprintf("run %d of voyage %s, which asks (%s): %s", id, r.Voyage, step, r.Question.Message)
	if yes {
		what = "approve"
	}
	if comment != "" {
		on += "; comment: " + comment
	}
	return s.change(ctx, account, by, Approve, o, what, on, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+runColumns+` FROM runs WHERE account = $1 AND id = $2 AND state = 'waiting' FOR UPDATE`, account, id)
		if err != nil {
			return err
		}
		r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Run])
		if errors.Is(err, pgx.ErrNoRows) || err == nil && (r.Question == nil || r.Question.Step != step) {
			return ErrNotAsked
		}
		if err != nil {
			return err
		}
		grants, err := grantsOf(ctx, tx, account, by.ID)
		if err != nil {
			return err
		}
		if err := r.mayAnswer(grants, by.ID, o); err != nil {
			return err
		}
		reply := RunReply{Step: step, Yes: yes, By: by.ID, Name: by.Name, Comment: comment, Second: !r.askedFor(by.ID)}
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&reply.At); err != nil {
			return err
		}
		if !reply.At.Before(r.Question.Until) {
			return ErrNotAsked // a worker is about to tell the course so
		}
		return one(tx.Exec(ctx, `UPDATE runs SET state = 'queued', resume = true, rerun = false, reply = $3 WHERE account = $1 AND id = $2`, account, id, reply))
	})
}

// Wait records that a run ended to wait for the answer of a person. One that
// somebody cancelled meanwhile does not wait.
func (w *Worker) Wait(ctx context.Context, account string, run int64, q RunQuestion, changed int, events []Event) error {
	q.Message = clean(q.Message)
	return pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		if err := state(one(tx.Exec(ctx, `UPDATE runs SET state = CASE WHEN cancel THEN 'interrupted' ELSE 'waiting' END, ended_at = CASE WHEN cancel THEN now() END,
				message = CASE WHEN cancel THEN 'cancelled' ELSE '' END, question = $3, reply = NULL, reminded = false, changed = $4, waits = waits + 1
			WHERE account = $1 AND id = $2 AND worker = $5 AND state = 'running'`, account, run, q, changed, w.id))); err != nil {
			return err
		}
		if err := tellOfRun(ctx, tx, account, run); err != nil {
			return err
		}
		return record(ctx, tx, account, run, events)
	})
}

// Overdue puts the runs back in the queue whose question nobody answered in
// time: the course hears of it. It returns how many.
func (w *Worker) Overdue(ctx context.Context, account string) (int64, error) {
	tag, err := w.s.pool.Exec(ctx, `UPDATE runs SET state = 'queued', resume = true, rerun = false
		WHERE account = $1 AND state = 'waiting' AND (question->>'until')::timestamptz <= now()`, account)
	return tag.RowsAffected(), err
}

// errAnswerer is why a run waits again: its reply counts no more.
var errAnswerer = errors.New("whoever answered may not do so any more")

// answerer checks again the rights of who replied to the question of a run, as
// they may have lost them since. Once the course has the answer, they no
// longer matter.
func (s *Store) answerer(ctx context.Context, account string, r *Run, o Object) error {
	if r.Reply == nil {
		return nil
	}
	grants, err := s.Grants(ctx, account, r.Reply.By)
	if err != nil || r.mayAnswer(grants, r.Reply.By, o) == nil {
		return err
	}
	var used bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM (SELECT `+readableEvent+` AS e FROM events WHERE account = $1 AND run = $2) x
		WHERE e->>'type' = 'op.end' AND e->'attrs'->>'question' = $3)`, account, r.ID, r.Reply.Step).Scan(&used); err != nil || used {
		return err
	}
	return errAnswerer
}

// waitAgain takes the reply of a run away, which then waits as before.
func (w *Worker) waitAgain(ctx context.Context, account string, j *Job) error {
	if err := pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE runs SET state = 'waiting', reply = NULL, waits = waits + 1 WHERE account = $1 AND id = $2 AND worker = $3 AND state = 'running'`, account, j.ID, w.id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return tellOfRun(ctx, tx, account, j.ID)
	}); err != nil {
		return err
	}
	return w.s.audit(ctx, account, Actor{Name: j.Reply.Name, Source: "worker"}, "answer", fmt.Sprintf("run %d of voyage %s: %v", j.ID, j.Voyage, errAnswerer), "denied")
}
