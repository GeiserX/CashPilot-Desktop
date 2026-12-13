package store

import (
	"database/sql"
	"errors"
)

// A refresh lists the containers first and writes the rows after, without the
// deploy lock and in any Desktop process. A deploy, a removal or a sweep that
// changes a row in between must win: the refresh's listing is older than the
// change. So each slug has a revision, a counter that every change of its row
// moves in the transaction of the change: a deploy or a restore
// (RecordDeployment), a write that inserts the row or names another container
// in it (UpsertDeployment), a delete (DeleteDeployment, DeleteDeploymentAt,
// RemoveDeploymentGeneration) and a removal mark (MarkRemoved). A write of
// the row's own container, as a status or stats update, keeps it.
//
// The refresh reads every revision before it lists (DeploymentRevisions), and
// writes and deletes only while the slug's revision is still the one it read
// (UpsertDeploymentAt, DeleteDeploymentAt), checked in the transaction of the
// write. A listing taken after the change reads the new revision, so a refresh
// that lists another container then is still written. A stop, a start, a
// restart and HoldDirect read the row with its revision
// (GetDeploymentWithRevision) and write the status back at it the same way.
//
// The revision lives in a table of its own, not in the row, so it outlives the
// row: a row removed after the listing is never brought back by it. A slug
// with no revision row is at revision 0. The table only grows by one row per
// slug ever deployed, and a revision never goes back.
const deploymentRevisionsDDL = `
	CREATE TABLE IF NOT EXISTS deployment_revisions (
		slug TEXT PRIMARY KEY,
		revision INTEGER NOT NULL
	);
`

// bumpRevisionSQL moves slug's revision on by one.
const bumpRevisionSQL = `INSERT INTO deployment_revisions(slug, revision) VALUES(?, 1)
	ON CONFLICT(slug) DO UPDATE SET revision = revision + 1`

// DeploymentRevisions returns each slug's revision, read in one statement. A
// slug it does not name is at revision 0.
func (s *Store) DeploymentRevisions() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT slug, revision FROM deployment_revisions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var slug string
		var rev int64
		if err := rows.Scan(&slug, &rev); err != nil {
			return nil, err
		}
		out[slug] = rev
	}
	return out, rows.Err()
}

// DeploymentRevision is slug's revision.
func (s *Store) DeploymentRevision(slug string) (int64, error) {
	var rev int64
	err := s.db.QueryRow(`SELECT revision FROM deployment_revisions WHERE slug = ?`, slug).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return rev, err
}

// UpsertDeploymentAt is UpsertDeployment while slug's revision is still rev,
// and reports whether it wrote. A row changed since rev was read stays as it is.
func (s *Store) UpsertDeploymentAt(dep Deployment, rev int64) (bool, error) {
	return s.writeDeployment(dep, false, &rev)
}

// DeleteDeploymentAt deletes slug's row while slug's revision is still rev,
// and reports whether it deleted one. A row changed since rev was read stays.
func (s *Store) DeleteDeploymentAt(slug string, rev int64) (bool, error) {
	return s.deleteDeployment(slug, &rev)
}

// deleteDeployment is DeleteDeployment, and DeleteDeploymentAt with at.
func (s *Store) deleteDeployment(slug string, at *int64) (bool, error) {
	var deleted bool
	err := s.inTx(func(tx *sql.Tx) error {
		deleted = false
		if at != nil {
			if ok, err := revisionIs(tx, slug, *at); err != nil || !ok {
				return err
			}
		}
		res, err := tx.Exec(`DELETE FROM deployments WHERE slug = ?`, slug)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err := tx.Exec(bumpRevisionSQL, slug); err != nil {
				return err
			}
		}
		// The Remove button takes everything of the slug, its generations
		// too. A refresh's delete keeps them (deployment_generations.go).
		if at == nil {
			if _, err := tx.Exec(`DELETE FROM deployment_generations WHERE slug = ?`, slug); err != nil {
				return err
			}
		}
		deleted = n > 0
		return nil
	})
	return deleted, err
}

// revisionIs reports whether slug's revision is rev.
func revisionIs(tx *sql.Tx, slug string, rev int64) (bool, error) {
	var now int64
	err := tx.QueryRow(`SELECT revision FROM deployment_revisions WHERE slug = ?`, slug).Scan(&now)
	if errors.Is(err, sql.ErrNoRows) {
		now, err = 0, nil
	}
	return now == rev, err
}

// inTx runs write in one transaction, and runs it all again while SQLite
// reports the database busy, as execWrite does for one statement. A
// transaction that read before another process wrote gets busy at its first
// write, so what write read is never stale when it commits.
func (s *Store) inTx(write func(tx *sql.Tx) error) error {
	return retryBusy(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := write(tx); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// GetDeploymentWithRevision is GetDeployment with slug's revision, read in one
// statement, for a caller that writes the row back with UpsertDeploymentAt: a
// stop, a start or a restart that writes the status it left the container in.
func (s *Store) GetDeploymentWithRevision(slug string) (Deployment, int64, bool, error) {
	var rev int64
	row := s.db.QueryRow(`
		SELECT d.slug, d.container_id, d.name, d.image, d.status, d.runtime, d.cpu_percent, d.memory_mb, d.custom_image, d.instances, d.wallet_address, d.created_at, d.updated_at, d.generation,
			COALESCE(r.revision, 0)
		FROM deployments d LEFT JOIN deployment_revisions r ON r.slug = d.slug
		WHERE d.slug = ?
	`, slug)
	dep, err := scanDeployment(withRevision{row, &rev})
	if errors.Is(err, sql.ErrNoRows) {
		return Deployment{}, 0, false, nil
	}
	if err != nil {
		return Deployment{}, 0, false, err
	}
	return dep, rev, true, nil
}

// withRevision scans a deployment row followed by its revision.
type withRevision struct {
	row scanner
	rev *int64
}

func (w withRevision) Scan(dest ...any) error {
	return w.row.Scan(append(dest, w.rev)...)
}
