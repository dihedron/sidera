package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/pkg/engine"
)

// CourseError is why a course cannot be loaded, as a worker found it.
type CourseError struct{ Text string }

func (e *CourseError) Error() string { return e.Text }

// VoyageOf is a voyage that the actor may see.
func (s *Store) VoyageOf(ctx context.Context, account string, by Actor, id int64) (Voyage, error) {
	v, err := s.ofVoyage(ctx, account, id)
	if err != nil {
		return v, err
	}
	return v, s.Allowed(ctx, account, by, See, v.object())
}

// Can tells whether the actor may do action on a voyage.
func (s *Store) Can(ctx context.Context, account string, by Actor, action Action, v Voyage) (bool, error) {
	err := s.Allowed(ctx, account, by, action, v.object())
	if errors.Is(err, ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

// Course asks a worker what the course of a voyage says of itself, and waits
// for the answer until ctx ends. A course that does not load is a CourseError.
func (s *Store) Course(ctx context.Context, account string, by Actor, voyage int64) (*engine.Course, error) {
	v, err := s.VoyageOf(ctx, account, by, voyage)
	if err != nil {
		return nil, err
	}
	var asked time.Time
	if err := s.pool.QueryRow(ctx, `INSERT INTO courses AS c (account, project_id, file, entry) VALUES ($1, $2, $3, $4)
		ON CONFLICT (account, project_id, file, entry) DO UPDATE SET asked_at = greatest(clock_timestamp(), c.asked_at) RETURNING asked_at`,
		account, v.Project, v.File, v.Entry).Scan(&asked); err != nil {
		return nil, known(err)
	}
	for {
		var (
			raw  []byte
			text string
		)
		err := s.pool.QueryRow(ctx, `SELECT course, error FROM courses WHERE account = $1 AND project_id = $2 AND file = $3 AND entry = $4 AND told_at >= $5`,
			account, v.Project, v.File, v.Entry, asked).Scan(&raw, &text)
		switch {
		case err == nil && text != "":
			return nil, &CourseError{text}
		case err == nil:
			c := &engine.Course{}
			return c, json.Unmarshal(raw, c)
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("no worker has read the course: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Question is a course for a worker to describe.
type Question struct {
	Project                int64
	Directory, File, Entry string
	// URL is of a project from Git, whose Commit the worker makes Directory of.
	URL, Commit string
	// Refused is why nobody may read the course, or "".
	Refused string
	asked   time.Time
}

// LastCourse is what the course of a voyage said of itself when a worker last
// read it, or nil: good to show while a worker reads it again.
func (s *Store) LastCourse(ctx context.Context, account string, v Voyage) (*engine.Course, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT course FROM courses WHERE account = $1 AND project_id = $2 AND file = $3 AND entry = $4 AND course IS NOT NULL`,
		account, v.Project, v.File, v.Entry).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := &engine.Course{}
	return c, json.Unmarshal(raw, c)
}

// Summaries are the sentences that say what the courses of voyages do, by the
// ID of the voyage. The workers are asked to read those that nobody has read
// yet, which are then there the next time.
func (s *Store) Summaries(ctx context.Context, account string, of []Voyage) (map[int64]string, error) {
	ids := make([]int64, len(of))
	for i, v := range of {
		ids[i] = v.ID
	}
	// what sidera recorded before 0.28.0 has no summary
	if _, err := s.pool.Exec(ctx, `INSERT INTO courses AS c (account, project_id, file, entry)
		SELECT DISTINCT account, project_id, file, entry FROM voyages WHERE account = $1 AND id = ANY($2)
		ON CONFLICT (account, project_id, file, entry) DO UPDATE SET asked_at = greatest(clock_timestamp(), c.asked_at)
		WHERE c.told_at >= c.asked_at AND NOT c.course::jsonb ? 'summary'`, account, ids); err != nil {
		return nil, known(err)
	}
	rows, err := s.pool.Query(ctx, `SELECT v.id, c.course->>'summary' FROM voyages v JOIN courses c USING (account, project_id, file, entry)
		WHERE v.account = $1 AND v.id = ANY($2) AND c.course->>'summary' <> ''`, account, ids)
	if err != nil {
		return nil, err
	}
	out := map[int64]string{}
	var (
		id   int64
		text string
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &text}, func() error {
		out[id] = text
		return nil
	})
	return out, err
}

// Question is the course that somebody asked about last, or nil: a person
// waits for that one, and nobody for those of a list. Two workers may get the
// same one, which does no harm.
func (w *Worker) Question(ctx context.Context, account string) (*Question, error) {
	var q Question
	err := w.s.pool.QueryRow(ctx, `SELECT c.project_id, p.directory, p.url, p.approved, c.file, c.entry, c.asked_at FROM courses c JOIN projects p ON p.account = c.account AND p.id = c.project_id
		WHERE c.account = $1 AND (c.told_at IS NULL OR c.told_at < c.asked_at) ORDER BY c.asked_at DESC LIMIT 1`, account).Scan(&q.Project, &q.Directory, &q.URL, &q.Commit, &q.File, &q.Entry, &q.asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err == nil && w.s.o.GitOnly && q.URL == "" {
		q.Refused = "The project is a directory of the machine, which runs in development mode only."
	}
	return &q, err
}

// Answer gives the course, or the text of the error.
func (w *Worker) Answer(ctx context.Context, account string, q *Question, course json.RawMessage, text string) error {
	if text != "" {
		course = nil
	}
	_, err := w.s.pool.Exec(ctx, `UPDATE courses SET told_at = $5, course = $6, error = $7 WHERE account = $1 AND project_id = $2 AND file = $3 AND entry = $4 AND (told_at IS NULL OR told_at < $5)`,
		account, q.Project, q.File, q.Entry, q.asked, course, clean(text))
	return err
}
