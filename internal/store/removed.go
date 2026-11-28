package store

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

// MarkRemoved records that the user removed slug. The next deploy
// (UpsertDeployment) or credentials save from the form clears it.
func (s *Store) MarkRemoved(slug string) error {
	_, err := s.execWrite(`INSERT OR REPLACE INTO removed_services(slug, removed_at) VALUES(?, datetime('now'))`, slug)
	return err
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
