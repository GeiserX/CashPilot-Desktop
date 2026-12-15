package store

import "time"

// The last restart count the restart watch (internal/services runtime_restarts.go)
// turned into events, per service's first copy, and the end of the last run it judged.
// Kept across app restarts: without it, a restart of the app either counts every
// restart a container ever had again, or forgets the ones made while it was closed.
const restartCheckpointsDDL = `
	CREATE TABLE IF NOT EXISTS restart_checkpoints (
		slug TEXT PRIMARY KEY,
		container_id TEXT NOT NULL,
		restart_count INTEGER NOT NULL,
		last_exit_at TEXT NOT NULL DEFAULT '',
		seen_at TEXT NOT NULL
	);
`

// RestartCheckpoint is one row of restart_checkpoints.
type RestartCheckpoint struct {
	Slug         string
	ContainerID  string
	RestartCount int
	// LastExitAt is when the last run the watch judged ended (zero when none), and
	// SeenAt when the watch last wrote this row.
	LastExitAt time.Time
	SeenAt     time.Time
}

// ListRestartCheckpoints returns every checkpoint by slug.
func (s *Store) ListRestartCheckpoints() (map[string]RestartCheckpoint, error) {
	rows, err := s.db.Query(`SELECT slug, container_id, restart_count, last_exit_at, seen_at FROM restart_checkpoints`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]RestartCheckpoint{}
	for rows.Next() {
		var c RestartCheckpoint
		var lastExit, seen string
		if err := rows.Scan(&c.Slug, &c.ContainerID, &c.RestartCount, &lastExit, &seen); err != nil {
			return nil, err
		}
		c.LastExitAt, _ = time.Parse(time.RFC3339Nano, lastExit)
		c.SeenAt, _ = time.Parse(time.RFC3339Nano, seen)
		out[c.Slug] = c
	}
	return out, rows.Err()
}

// SetRestartCheckpoint writes slug's checkpoint.
func (s *Store) SetRestartCheckpoint(c RestartCheckpoint) error {
	lastExit := ""
	if !c.LastExitAt.IsZero() {
		lastExit = c.LastExitAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := s.execWrite(`
		INSERT INTO restart_checkpoints(slug, container_id, restart_count, last_exit_at, seen_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(slug) DO UPDATE SET container_id = excluded.container_id, restart_count = excluded.restart_count,
			last_exit_at = excluded.last_exit_at, seen_at = excluded.seen_at
	`, c.Slug, c.ContainerID, c.RestartCount, lastExit, c.SeenAt.UTC().Format(time.RFC3339Nano))
	return err
}
