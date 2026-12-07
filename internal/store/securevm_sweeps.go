package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// securevmSweepsDDL is the record of the host-copy sweep that runs once per
// install of the Linux Secure VM (docs/design/secure-linux-vm.md, "Docker
// itself restarts containers"). The table is forward-only: no later version
// drops or renames it, and a column it gains comes by a guarded ALTER
// (Store.migrate).
const securevmSweepsDDL = `
	CREATE TABLE IF NOT EXISTS securevm_sweeps (
		install_id TEXT PRIMARY KEY,
		swept_at INTEGER NOT NULL,
		removed TEXT NOT NULL DEFAULT '[]',
		others TEXT NOT NULL DEFAULT '[]',
		skipped TEXT NOT NULL DEFAULT '[]',
		done INTEGER NOT NULL DEFAULT 0,
		owed TEXT NOT NULL DEFAULT '[]'
	);
`

// SecureVMSweep is what one sweep did: the host copies Desktop removed, the
// ones it named and left, and the sockets it could not open. Done is a
// sweep that finished; a record that is not done keeps what a failed sweep
// already removed, and the sweep runs again. Owed are the slugs whose
// removal through the services a sweep still owes: their container went,
// their deployment row did not. Any Desktop process that reads the record
// takes them on, done or not, until one removal succeeds. Settled is only
// written: the owed slugs this sweep removed, which leave Owed.
type SecureVMSweep struct {
	InstallID string
	SweptAt   time.Time
	Removed   []string
	Others    []string
	Skipped   []string
	Done      bool
	Owed      []string
	Settled   []string
}

// RecordSecureVMSweep records the sweep of installID. The window and the
// --daemon helper can each sweep the same install, and the later one can
// find nothing because the first already removed it. So a second record
// keeps the first one's time and adds its names to the first one's lists,
// in one statement: an empty record never hides one that removed a copy.
// done never goes back to 0. Owed is the row's and the record's owed slugs
// without the record's Settled ones, so a slug leaves only once a removal
// of it succeeded, in whichever process.
func (s *Store) RecordSecureVMSweep(rec SecureVMSweep) error {
	if rec.SweptAt.IsZero() {
		rec.SweptAt = time.Now()
	}
	list := func(v []string) string {
		if v == nil {
			v = []string{}
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	done := 0
	if rec.Done {
		done = 1
	}
	owed := slices.DeleteFunc(slices.Clone(rec.Owed), func(slug string) bool { return slices.Contains(rec.Settled, slug) })
	_, err := s.execWrite(`INSERT INTO securevm_sweeps (install_id, swept_at, removed, others, skipped, done, owed) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(install_id) DO UPDATE SET
		removed = `+sweepUnion("removed")+`,
		others = `+sweepUnion("others")+`,
		skipped = `+sweepUnion("skipped")+`,
		done = MAX(securevm_sweeps.done, excluded.done),
		owed = (SELECT json_group_array(value) FROM (
			SELECT value FROM json_each(securevm_sweeps.owed) WHERE type = 'text'
			EXCEPT SELECT value FROM json_each(?) WHERE type = 'text'
			UNION SELECT value FROM json_each(excluded.owed) WHERE type = 'text'
			ORDER BY value))`,
		rec.InstallID, rec.SweptAt.Unix(), list(rec.Removed), list(rec.Others), list(rec.Skipped), done, list(owed), list(rec.Settled))
	return err
}

// sweepUnion is the SQL for the sorted union of column's list in the row
// and in the new record. Only text items count: an older row can hold null.
func sweepUnion(column string) string {
	return `(SELECT json_group_array(value) FROM (
		SELECT value FROM json_each(securevm_sweeps.` + column + `) WHERE type = 'text'
		UNION SELECT value FROM json_each(excluded.` + column + `) WHERE type = 'text'
		ORDER BY value))`
}

// GetSecureVMSweep is the sweep recorded for installID, and whether there is one.
func (s *Store) GetSecureVMSweep(installID string) (SecureVMSweep, bool, error) {
	var (
		rec                            SecureVMSweep
		at                             int64
		removed, others, skipped, owed string
		done                           int
	)
	err := s.db.QueryRow(`SELECT install_id, swept_at, removed, others, skipped, done, owed FROM securevm_sweeps WHERE install_id = ?`, installID).
		Scan(&rec.InstallID, &at, &removed, &others, &skipped, &done, &owed)
	if errors.Is(err, sql.ErrNoRows) {
		return SecureVMSweep{}, false, nil
	}
	if err != nil {
		return SecureVMSweep{}, false, err
	}
	rec.SweptAt, rec.Done = time.Unix(at, 0), done != 0
	for _, f := range []struct {
		raw string
		out *[]string
	}{{removed, &rec.Removed}, {others, &rec.Others}, {skipped, &rec.Skipped}, {owed, &rec.Owed}} {
		if err := json.Unmarshal([]byte(f.raw), f.out); err != nil {
			return SecureVMSweep{}, false, err
		}
	}
	return rec, true, nil
}
