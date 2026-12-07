package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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
// copies the writer read, written before it removes any of them: each
// replaces the row's entry of its slug, as the entry the writer gives, with
// a new ID when it gives none. The row keeps the entries the writer took
// from it. Settled and Released are only written: Settled are the row's
// entries this sweep settled, which leave Owed; Released are the entries it
// claimed (ClaimSweepOwed), or wrote with its lease, and did not settle,
// whose lease ends.
type SecureVMSweep struct {
	InstallID string
	SweptAt   time.Time
	Removed   []string
	Others    []string
	Skipped   []string
	Done      bool
	Owed      []SweepOwed
	Settled   []SweepOwed
	Released  []SweepOwed
}

// SweepOwed is one slug a sweep owes the services. Addr is the address of
// the engine its copies were last read on, as allow.HostCopy.Addr carries
// it; "" is not known. ID names the entry: each write of the slug makes a
// new one, so an entry another process wrote since is never taken for the
// one a process read. An entry from before IDs has none until a claim gives
// it one. Lease is the process that claimed or wrote the entry, and LeaseAt
// when, in Unix seconds: while the lease lasts no other process claims it.
type SweepOwed struct {
	Slug    string `json:"slug"`
	Addr    string `json:"addr"`
	ID      string `json:"id,omitempty"`
	Lease   string `json:"lease,omitempty"`
	LeaseAt int64  `json:"lease_at,omitempty"`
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

// Same reports that o and e are one entry of the row: the same ID, or, for
// entries from before IDs, the same slug and address.
func (o SweepOwed) Same(e SweepOwed) bool {
	if o.ID != "" || e.ID != "" {
		return o.ID == e.ID
	}
	return o.Slug == e.Slug && o.Addr == e.Addr
}

// NewSweepOwedID is a new entry ID.
func NewSweepOwedID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// parseOwed reads a row's owed list. An item that is neither a slug nor an
// entry, or names no slug, is skipped: an older row can hold null.
func parseOwed(raw string) ([]SweepOwed, error) {
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	var out []SweepOwed
	for _, item := range items {
		var o SweepOwed
		if json.Unmarshal(item, &o) == nil && o.Slug != "" {
			out = append(out, o)
		}
	}
	return out, nil
}

// RecordSecureVMSweep records the sweep of installID. The window and the
// --daemon helper can each sweep the same install, and the later one can
// find nothing because the first already removed it. So a second record
// keeps the first one's time and adds its names to the first one's lists,
// in one transaction: an empty record never hides one that removed a copy.
// done never goes back to 0. Owed becomes the row's entries without the
// record's Settled ones and without the slugs the record owes, plus the
// record's owed entries, each with its ID, lease and lease time, and a new
// ID when it has none: for a slug in both, the record's entry wins, being
// the later read. Released entries the row still holds under the same lease
// lose it. So an entry leaves only once a removal of it succeeded, in
// whichever process, and a slug comes back only when a writer reads a copy
// of it again.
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
	return s.sweepOwedTx(rec.InstallID, func(tx *sql.Tx, row []SweepOwed) error {
		owed := []SweepOwed{}
		for _, e := range row {
			if slices.ContainsFunc(rec.Settled, e.Same) || slices.ContainsFunc(rec.Owed, func(o SweepOwed) bool { return o.Slug == e.Slug }) {
				continue
			}
			if slices.ContainsFunc(rec.Released, func(r SweepOwed) bool { return r.Same(e) && r.Lease == e.Lease }) {
				e.Lease, e.LeaseAt = "", 0
			}
			owed = append(owed, e)
		}
		for _, o := range rec.Owed {
			if o.Slug != "" && !slices.ContainsFunc(owed, func(e SweepOwed) bool { return e.Slug == o.Slug }) {
				if o.ID == "" {
					o.ID = NewSweepOwedID()
				}
				owed = append(owed, o)
			}
		}
		slices.SortStableFunc(owed, func(a, b SweepOwed) int { return strings.Compare(a.Slug, b.Slug) })
		_, err := tx.Exec(`INSERT INTO securevm_sweeps (install_id, swept_at, removed, others, skipped, done, owed) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(install_id) DO UPDATE SET
			removed = `+sweepUnion("removed")+`,
			others = `+sweepUnion("others")+`,
			skipped = `+sweepUnion("skipped")+`,
			done = MAX(securevm_sweeps.done, excluded.done),
			owed = excluded.owed`,
			rec.InstallID, rec.SweptAt.Unix(), list(strs(rec.Removed)), list(strs(rec.Others)), list(strs(rec.Skipped)), done, list(owed))
		return err
	})
}

// ClaimSweepOwed claims the row's entry o for the process lease, so that
// only this process sends its slug to the services. It succeeds only while
// the row still holds that entry (Same), with no lease, a lease of this
// process, or a lease taken at least ttl before now. It answers the entry as
// claimed, with an ID. An entry settled or written again since o was read
// is not claimed: the caller's view of it is stale.
func (s *Store) ClaimSweepOwed(installID string, o SweepOwed, lease string, now time.Time, ttl time.Duration) (SweepOwed, bool, error) {
	var claimed SweepOwed
	var ok bool
	err := s.sweepOwedTx(installID, func(tx *sql.Tx, row []SweepOwed) error {
		ok = false
		i := slices.IndexFunc(row, o.Same)
		if i < 0 {
			return nil
		}
		e := row[i]
		if e.Lease != "" && e.Lease != lease && now.Sub(time.Unix(e.LeaseAt, 0)) < ttl {
			return nil
		}
		if e.ID == "" {
			e.ID = NewSweepOwedID()
		}
		e.Lease, e.LeaseAt = lease, now.Unix()
		row[i] = e
		b, _ := json.Marshal(row)
		if _, err := tx.Exec(`UPDATE securevm_sweeps SET owed = ? WHERE install_id = ?`, string(b), installID); err != nil {
			return err
		}
		claimed, ok = e, true
		return nil
	})
	return claimed, ok, err
}

// sweepOwedTx runs write in one transaction with installID's owed entries
// as the row holds them (none without a row), and commits. A busy database,
// or a write by another process since the read, runs it again.
func (s *Store) sweepOwedTx(installID string, write func(tx *sql.Tx, row []SweepOwed) error) error {
	return retryBusy(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		raw := "[]"
		if err := tx.QueryRow(`SELECT owed FROM securevm_sweeps WHERE install_id = ?`, installID).Scan(&raw); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		row, err := parseOwed(raw)
		if err != nil {
			return err
		}
		if err := write(tx, row); err != nil {
			return err
		}
		return tx.Commit()
	})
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
	if rec.Owed, err = parseOwed(owed); err != nil {
		return SecureVMSweep{}, false, err
	}
	return rec, true, nil
}
