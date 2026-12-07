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
// removal through the services a sweep still owes, each with the address of
// the engine its copies were last read on: their deployment row did not go.
// Any Desktop process that reads the record takes them on, done or not,
// until one removal succeeds. On a write, Owed are only the slugs whose
// copies the writer read, never ones it took from the record: the row keeps
// those itself, and one the row no longer owes was settled, so naming it
// again would bring it back. Settled is only written: the owed slugs this
// sweep removed, which leave Owed.
type SecureVMSweep struct {
	InstallID string
	SweptAt   time.Time
	Removed   []string
	Others    []string
	Skipped   []string
	Done      bool
	Owed      []SweepOwed
	Settled   []string
}

// SweepOwed is one slug a sweep owes the services. Addr is the address of
// the engine its copies were last read on, as allow.HostCopy.Addr carries
// it; "" is not known.
type SweepOwed struct {
	Slug string `json:"slug"`
	Addr string `json:"addr"`
}

// UnmarshalJSON reads an entry of either form: an object, or a plain slug
// as a record from before the address wrote it, whose address is not known.
func (o *SweepOwed) UnmarshalJSON(b []byte) error {
	var slug string
	if err := json.Unmarshal(b, &slug); err == nil {
		*o = SweepOwed{Slug: slug}
		return nil
	}
	type plain SweepOwed
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*o = SweepOwed(p)
	return nil
}

// RecordSecureVMSweep records the sweep of installID. The window and the
// --daemon helper can each sweep the same install, and the later one can
// find nothing because the first already removed it. So a second record
// keeps the first one's time and adds its names to the first one's lists,
// in one statement: an empty record never hides one that removed a copy.
// done never goes back to 0. Owed is the row's owed slugs without the
// record's Settled ones, whatever their address, plus the record's owed
// slugs, which the writer read; for a slug in both, the record's address
// wins, being the later read. So a slug leaves only once a removal of it
// succeeded, in whichever process, and comes back only when a writer reads
// a copy of it again.
func (s *Store) RecordSecureVMSweep(rec SecureVMSweep) error {
	if rec.SweptAt.IsZero() {
		rec.SweptAt = time.Now()
	}
	list := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	strs := func(v []string) []string {
		if v == nil {
			return []string{}
		}
		return v
	}
	done := 0
	if rec.Done {
		done = 1
	}
	owed := []SweepOwed{}
	for _, o := range rec.Owed {
		if o.Slug != "" && !slices.Contains(rec.Settled, o.Slug) {
			owed = append(owed, o)
		}
	}
	_, err := s.execWrite(`INSERT INTO securevm_sweeps (install_id, swept_at, removed, others, skipped, done, owed) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(install_id) DO UPDATE SET
		removed = `+sweepUnion("removed")+`,
		others = `+sweepUnion("others")+`,
		skipped = `+sweepUnion("skipped")+`,
		done = MAX(securevm_sweeps.done, excluded.done),
		owed = (SELECT json_group_array(json_object('slug', slug, 'addr', addr)) FROM (
			SELECT slug, addr FROM (
				SELECT CASE type WHEN 'text' THEN value ELSE json_extract(value, '$.slug') END AS slug,
					CASE type WHEN 'object' THEN coalesce(json_extract(value, '$.addr'), '') ELSE '' END AS addr
				FROM json_each(securevm_sweeps.owed) WHERE type IN ('text', 'object'))
			WHERE typeof(slug) = 'text' AND slug != ''
				AND slug NOT IN (SELECT value FROM json_each(?) WHERE type = 'text')
				AND slug NOT IN (SELECT json_extract(value, '$.slug') FROM json_each(excluded.owed) WHERE type = 'object')
			UNION SELECT json_extract(value, '$.slug'), json_extract(value, '$.addr') FROM json_each(excluded.owed) WHERE type = 'object'
			ORDER BY slug))`,
		rec.InstallID, rec.SweptAt.Unix(), list(strs(rec.Removed)), list(strs(rec.Others)), list(strs(rec.Skipped)), done, list(owed), list(strs(rec.Settled)))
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
	}{{removed, &rec.Removed}, {others, &rec.Others}, {skipped, &rec.Skipped}} {
		if err := json.Unmarshal([]byte(f.raw), f.out); err != nil {
			return SecureVMSweep{}, false, err
		}
	}
	if err := json.Unmarshal([]byte(owed), &rec.Owed); err != nil {
		return SecureVMSweep{}, false, err
	}
	rec.Owed = slices.DeleteFunc(rec.Owed, func(o SweepOwed) bool { return o.Slug == "" })
	return rec, true, nil
}
