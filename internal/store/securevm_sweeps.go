package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// securevmSweepsDDL is the record of the host-copy sweep that runs once per
// install of the Linux Secure VM (docs/design/secure-linux-vm.md, "Docker
// itself restarts containers"). The table is forward-only: no later version
// drops or renames it.
const securevmSweepsDDL = `
	CREATE TABLE IF NOT EXISTS securevm_sweeps (
		install_id TEXT PRIMARY KEY,
		swept_at INTEGER NOT NULL,
		removed TEXT NOT NULL DEFAULT '[]',
		others TEXT NOT NULL DEFAULT '[]',
		skipped TEXT NOT NULL DEFAULT '[]'
	);
`

// SecureVMSweep is what one sweep did: the host copies Desktop removed, the
// ones it named and left, and the sockets it could not open.
type SecureVMSweep struct {
	InstallID string
	SweptAt   time.Time
	Removed   []string
	Others    []string
	Skipped   []string
}

// RecordSecureVMSweep records the sweep of installID. A second record for the
// same install replaces the first.
func (s *Store) RecordSecureVMSweep(rec SecureVMSweep) error {
	if rec.SweptAt.IsZero() {
		rec.SweptAt = time.Now()
	}
	list := func(v []string) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	_, err := s.execWrite(`INSERT INTO securevm_sweeps (install_id, swept_at, removed, others, skipped) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(install_id) DO UPDATE SET swept_at = excluded.swept_at, removed = excluded.removed,
		others = excluded.others, skipped = excluded.skipped`,
		rec.InstallID, rec.SweptAt.Unix(), list(rec.Removed), list(rec.Others), list(rec.Skipped))
	return err
}

// GetSecureVMSweep is the sweep recorded for installID, and whether there is one.
func (s *Store) GetSecureVMSweep(installID string) (SecureVMSweep, bool, error) {
	var (
		rec                      SecureVMSweep
		at                       int64
		removed, others, skipped string
	)
	err := s.db.QueryRow(`SELECT install_id, swept_at, removed, others, skipped FROM securevm_sweeps WHERE install_id = ?`, installID).
		Scan(&rec.InstallID, &at, &removed, &others, &skipped)
	if errors.Is(err, sql.ErrNoRows) {
		return SecureVMSweep{}, false, nil
	}
	if err != nil {
		return SecureVMSweep{}, false, err
	}
	rec.SweptAt = time.Unix(at, 0)
	for _, f := range []struct {
		raw string
		out *[]string
	}{{removed, &rec.Removed}, {others, &rec.Others}, {skipped, &rec.Skipped}} {
		if err := json.Unmarshal([]byte(f.raw), f.out); err != nil {
			return SecureVMSweep{}, false, err
		}
	}
	return rec, true, nil
}
