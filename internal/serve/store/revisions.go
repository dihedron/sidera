package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/lang"
)

// Revision is a commit of a project that a worker found at the end of its
// branch.
type Revision struct {
	Commit     string
	Author     string // as the commit says: anybody can write any name there
	Subject    string
	MadeAt     time.Time
	FoundAt    time.Time
	Base       string // the approved commit that Changes starts from, "" for none
	Changes    string
	Whole      bool   // Changes has all of them
	Problems   string // why courses of voyages do not load
	ApprovedBy string
	ApprovedAt *time.Time
}

// AddGitProject adds a project that is a branch of a Git repository. No
// commit of it is used before somebody approves one.
func (s *Store) AddGitProject(ctx context.Context, account string, by Actor, name, url, branch string) (id int64, err error) {
	if err := errors.Join(CheckName(name), lang.CheckGitURL(url), lang.CheckRef(branch)); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Administer, Account, "add project", fmt.Sprintf("%s %s branch %s", name, url, branch), func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO projects (account, name, url, branch) VALUES ($1, $2, $3, $4) RETURNING id`, account, name, url, branch).Scan(&id)
	})
	return id, err
}

// ProjectOf is a project that the actor may see.
func (s *Store) ProjectOf(ctx context.Context, account string, by Actor, id int64) (Project, error) {
	if err := s.Allowed(ctx, account, by, See, Object{Kind: OfProject, ID: id}); err != nil {
		return Project{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+projectColumns+` FROM projects WHERE account = $1 AND id = $2`, account, id)
	if err != nil {
		return Project{}, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Project])
	return p, known(err)
}

// Revisions are the newest commits that were found of a project. Only those
// that can be approved next have their changes.
func (s *Store) Revisions(ctx context.Context, account string, by Actor, project int64, limit int) ([]Revision, error) {
	if err := s.Allowed(ctx, account, by, See, Object{Kind: OfProject, ID: project}); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT r.commit, r.author, r.subject, r.made_at, r.found_at, r.base, CASE WHEN r.approved_at IS NULL AND r.base = p.approved THEN r.changes ELSE '' END,
		r.whole, r.problems, r.approved_by, r.approved_at FROM revisions r JOIN projects p ON p.account = r.account AND p.id = r.project_id
		WHERE r.account = $1 AND r.project_id = $2 ORDER BY r.found_at DESC, r.commit LIMIT $3`, account, project, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Revision])
}

// Approve makes commit the one that runs of a project use from now on. base
// is the commit that was approved when the person looked at the changes: it
// is ErrMoved if that is another one by now. A commit that was approved
// before can be approved again, to go back.
func (s *Store) Approve(ctx context.Context, account string, by Actor, project int64, commit, base string) error {
	o := Object{Kind: OfProject, ID: project}
	return s.change(ctx, account, by, Approve, o, "approve", fmt.Sprintf("commit %s of %s, after %s", commit, o, cmp.Or(base, "none")), func(tx pgx.Tx) error {
		return approve(ctx, tx, account, by, project, commit, base)
	})
}

// approve makes commit the one that runs of the project use. base is the
// approved commit that the person compared it with: if somebody approved
// another in the meantime, what they looked at is no longer the change they
// make, and the approval is refused.
func approve(ctx context.Context, tx pgx.Tx, account string, by Actor, project int64, commit, base string) error {
	var approved string
	if err := tx.QueryRow(ctx, `SELECT approved FROM projects WHERE account = $1 AND id = $2 AND url <> '' FOR UPDATE`, account, project).Scan(&approved); err != nil {
		return err
	}
	if approved != base {
		return fmt.Errorf("%w you looked at the changes: look again", ErrMoved)
	}
	// what somebody approves for the first time is what they were shown
	if err := one(tx.Exec(ctx, `UPDATE revisions SET approved_by = $4, approved_at = now() WHERE account = $1 AND project_id = $2 AND commit = $3 AND (base = $5 OR approved_at IS NOT NULL)`,
		account, project, commit, by.Name, base)); err != nil {
		return err
	}
	// the pages show what the courses say of themselves in it
	if _, err := tx.Exec(ctx, `UPDATE courses SET asked_at = greatest(clock_timestamp(), asked_at) WHERE account = $1 AND project_id = $2`, account, project); err != nil {
		return err
	}
	// the changes of the others are now against another commit
	_, err := tx.Exec(ctx, `UPDATE projects SET approved = $3, asked_at = clock_timestamp() WHERE account = $1 AND id = $2`, account, project, commit)
	return err
}

// SetApproval says whether new commits of a project wait for a person. If
// not, each is approved as it is found.
func (s *Store) SetApproval(ctx context.Context, account string, by Actor, project int64, on bool) error {
	what := "approve commits without a person"
	if on {
		what = "approve commits by a person"
	}
	o := Object{Kind: OfProject, ID: project}
	return s.change(ctx, account, by, Administer, o, what, o.String(), func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE projects SET approval = $3, asked_at = clock_timestamp() WHERE account = $1 AND id = $2 AND url <> ''`, account, project, on))
	})
}

// Look asks a worker to look for new commits now.
func (s *Store) Look(ctx context.Context, account string, by Actor, project int64) error {
	o := Object{Kind: OfProject, ID: project}
	return s.change(ctx, account, by, Approve, o, "look for commits", o.String(), func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE projects SET asked_at = clock_timestamp() WHERE account = $1 AND id = $2 AND url <> ''`, account, project))
	})
}

// Due is a project from Git at whose commits nobody has looked for the time
// every, or since somebody asked; or nil. Two workers may get the same one,
// which does no harm.
func (w *Worker) Due(ctx context.Context, account string, every time.Duration) (*Project, error) {
	rows, err := w.s.pool.Query(ctx, `SELECT `+projectColumns+` FROM projects WHERE account = $1 AND url <> ''
		AND (heard_at IS NULL OR heard_at < asked_at OR looked_at < clock_timestamp() - $2::interval) ORDER BY looked_at NULLS FIRST LIMIT 1`, account, every)
	if err != nil {
		return nil, err
	}
	p, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Project])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// CoursesOf are the courses that the voyages of a project name.
func (w *Worker) CoursesOf(ctx context.Context, account string, project int64) ([]Question, error) {
	rows, err := w.s.pool.Query(ctx, `SELECT DISTINCT file, entry FROM voyages WHERE account = $1 AND project_id = $2 ORDER BY file, entry`, account, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Question, error) {
		q := Question{Project: project}
		return q, row.Scan(&q.File, &q.Entry)
	})
}

// Found records what is at the end of the branch of a project: r is nil if
// that is the approved commit. A commit of a project without approval is
// approved at once.
func (w *Worker) Found(ctx context.Context, account string, p *Project, r *Revision) error {
	var kept Entry
	err := pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) (err error) {
		var approval bool
		var approved string
		if err := tx.QueryRow(ctx, `UPDATE projects SET heard_at = $3, looked_at = clock_timestamp(), error = '' WHERE account = $1 AND id = $2 RETURNING approval, approved`, account, p.ID, p.AskedAt).Scan(&approval, &approved); err != nil {
			return known(err)
		}
		if r == nil || approved != r.Base {
			return nil // the next look finds what has changed
		}
		var first bool
		if err := tx.QueryRow(ctx, `INSERT INTO revisions (account, project_id, commit, author, subject, made_at, base, changes, whole, problems) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (account, project_id, commit) DO UPDATE SET base = excluded.base, changes = excluded.changes, whole = excluded.whole, problems = excluded.problems RETURNING xmax = 0`,
			account, p.ID, r.Commit, clean(r.Author), clean(r.Subject), r.MadeAt, r.Base, clean(r.Changes), r.Whole, clean(r.Problems)).Scan(&first); err != nil {
			return err
		}
		if approval {
			if !first {
				return nil
			}
			return (&about{project: p.ID, projectName: p.Name}).tell(ctx, tx, account, EventCommit)
		}
		by := Actor{Name: "no approval needed", Source: "worker"}
		if err := approve(ctx, tx, account, by, p.ID, r.Commit, r.Base); err != nil {
			return err
		}
		kept, err = audit(ctx, tx, account, by, "approve", fmt.Sprintf("commit %s of project %d, after %s", r.Commit, p.ID, cmp.Or(r.Base, "none")), "ok")
		return err
	})
	if err == nil {
		w.s.audited(account, kept)
	}
	return err
}

// NotFound records why a worker could not look at the commits of a project.
func (w *Worker) NotFound(ctx context.Context, account string, p *Project, text string) error {
	_, err := w.s.pool.Exec(ctx, `UPDATE projects SET heard_at = $3, looked_at = clock_timestamp(), error = $4 WHERE account = $1 AND id = $2`, account, p.ID, p.AskedAt, clean(text))
	return err
}

// Needed are the commits that runs may still use: the approved ones, and
// those of runs that have not ended or can be resumed.
func (w *Worker) Needed(ctx context.Context, account string) ([]string, error) {
	rows, err := w.s.pool.Query(ctx, `SELECT approved FROM projects WHERE account = $1
		UNION SELECT unnest(ARRAY[commit, fleet_commit]) FROM runs WHERE account = $1 AND state IN ('queued', 'running', 'waiting', 'interrupted')`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
