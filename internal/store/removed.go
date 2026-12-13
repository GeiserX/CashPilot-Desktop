package store

import "database/sql"

// removedServicesDDL is created by migrate. A service the user removed keeps its
// saved credentials, so without this mark the reminders would count it as in use
// for ever. The web app keeps the same mark (_removed_deployment:<slug>).
// PurgeOldData never reaches it: the removal must outlive the event history.
const removedServicesDDL = `
	CREATE TABLE IF NOT EXISTS removed_services (
		slug TEXT PRIMARY KEY,
		removed_at TEXT NOT NULL DEFAULT (datetime('now'))
	);
`

// seedRemovedServicesSQL marks, once, the removals made before the mark existed:
// a service whose newest add or remove event is "removed" and that has no
// deployment row. Saved credentials alone never seed a mark: a service set up
// only by its credentials (Grass) has no deploy events at all. A removal whose
// events PurgeOldData already deleted cannot be found.
var seedRemovedServicesSQL = `
	INSERT OR IGNORE INTO removed_services(slug, removed_at)
	SELECT e.slug, e.created_at FROM runtime_events e
	WHERE e.event = 'removed'
	  AND e.id = (SELECT MAX(id) FROM runtime_events
	              WHERE slug = e.slug AND event IN ('removed', 'deployed', 'restored', 'proxied_deployed'))
	  AND NOT EXISTS (SELECT 1 FROM deployments d WHERE d.slug = e.slug)
`

// migrateRemovedServices creates the table and, only when it is new, seeds it.
// The check, the create and the seed are one transaction: a seed that fails or
// is cut off leaves no table behind, so the next start seeds again.
func (s *Store) migrateRemovedServices() error {
	return retryBusy(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		var existed int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'removed_services'`).Scan(&existed); err != nil {
			return err
		}
		if existed > 0 {
			return nil
		}
		if _, err := tx.Exec(removedServicesDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(seedRemovedServicesSQL); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// MarkRemoved records that the user removed slug. A real re-add clears it: a
// deploy, a restore, a routed or proxied copy, or a credentials save from the
// form, an import or a worker deploy. A write of the row never does: a refresh
// or a status write runs without the deploy lock, and a stale write must not
// undo a removal. The mark moves slug's revision, so a refresh or a status
// write that read before it writes nothing of slug (deployment_revisions.go).
func (s *Store) MarkRemoved(slug string) error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO removed_services(slug, removed_at) VALUES(?, datetime('now'))`, slug); err != nil {
			return err
		}
		_, err := tx.Exec(bumpRevisionSQL, slug)
		return err
	})
}

// ClearRemoved forgets the removal of slug: the user added it again.
func (s *Store) ClearRemoved(slug string) error {
	_, err := s.execWrite(`DELETE FROM removed_services WHERE slug = ?`, slug)
	return err
}

// RemovedSlugs returns every service removed and not added again since. It
// returns its error: a read that failed is unknown, never "nothing removed".
func (s *Store) RemovedSlugs() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT slug FROM removed_services`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, err
		}
		out[slug] = true
	}
	return out, rows.Err()
}
