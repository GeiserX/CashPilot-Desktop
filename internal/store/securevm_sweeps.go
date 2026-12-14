package store

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// securevmSweepsDDL is the record of the host-copy sweep that runs once per
// install of the Linux Secure VM (docs/design/secure-linux-vm.md, "Docker
// itself restarts containers"). The table is forward-only: no later version
// drops or renames it, and a column it gains comes by a guarded ALTER
// (Store.migrate), as done and owed did.
const securevmSweepsDDL = `
	CREATE TABLE IF NOT EXISTS securevm_sweeps (
		install_id TEXT PRIMARY KEY,
		swept_at INTEGER NOT NULL,
		removed TEXT NOT NULL DEFAULT '[]',
		others TEXT NOT NULL DEFAULT '[]',
		skipped TEXT NOT NULL DEFAULT '[]',
		done INTEGER NOT NULL DEFAULT 0,
		owed TEXT NOT NULL DEFAULT '[]',
		late TEXT NOT NULL DEFAULT '[]'
	);
`

// SecureVMSweep is what one sweep did: the host copies Desktop removed, the
// ones it named and left, and the sockets it could not open. Done is a
// sweep that finished; a record that is not done keeps what a failed sweep
// already removed, and the sweep runs again. Owed are the removals through
// the services a sweep still owes: their deployment row did not go. Any
// Desktop process that reads the record takes them on, done or not, until
// one settles them. Settled is only written: the entries the writer settled,
// which leave Owed. Late are the slugs a sweep left a copy of Desktop's of,
// such as one deployed while it ran under a lock it did not hold: a sweep runs
// again while one is there, done or not. Cleared is only written: the slugs
// the writer held and found no copy of Desktop's of, which leave Late.
type SecureVMSweep struct {
	InstallID string
	SweptAt   time.Time
	Removed   []string
	Others    []string
	Skipped   []string
	Done      bool
	Owed      []SweepOwed
	Settled   []SweepOwed
	Late      []string
	Cleared   []string
}

// SweepOwed is one removal a sweep owes the services. Addr is the address of
// the engine the slug's copies were last read on, as allow.HostCopy.Addr
// carries it; "" is not known. Socket is the socket file the list read
// there, zero over tcp, and Daemon the ID the engine gave that list: with
// Addr they name the engine (allow.EngineRef.Same). Gen is the
// Deployment.Generation of the row the sweep read with the copies: the
// removal takes that row only. "" is an entry from before the generation,
// which names no row.
type SweepOwed struct {
	Slug   string         `json:"slug"`
	Addr   string         `json:"addr"`
	Socket allow.SocketID `json:"socket,omitzero"`
	Daemon string         `json:"daemon,omitempty"`
	Gen    string         `json:"gen,omitempty"`
}

// Ref is the engine o is owed on.
func (o SweepOwed) Ref() allow.EngineRef {
	return allow.EngineRef{Addr: o.Addr, Socket: o.Socket, Daemon: o.Daemon}
}

// CompareOwed orders entries by slug, address, socket, daemon and generation.
func CompareOwed(a, b SweepOwed) int {
	return cmp.Or(strings.Compare(a.Slug, b.Slug), strings.Compare(a.Addr, b.Addr),
		cmp.Compare(a.Socket.Dev, b.Socket.Dev), cmp.Compare(a.Socket.Ino, b.Socket.Ino),
		strings.Compare(a.Daemon, b.Daemon), strings.Compare(a.Gen, b.Gen))
}

// UnmarshalJSON reads an entry of either form: an object, or a plain slug
// as a record from before the address wrote it, whose address is not known.
// An object's other fields, which older builds wrote, are dropped.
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
// done never goes back to 0. Owed becomes the row's entries and the
// record's, each once, without the record's Settled ones. So an entry
// leaves only once a process settled it, and a write that carries an entry
// another process settled since brings it back: its next removal finds the
// row gone or replaced and settles it (services.ErrDeploymentSuperseded).
// Late becomes the row's slugs and the record's, without its Cleared ones.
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
	return s.sweepOwedTx(rec.InstallID, func(tx *sql.Tx, row []SweepOwed, rowLate []string) error {
		owed := []SweepOwed{}
		for _, o := range append(row, rec.Owed...) {
			if o.Slug != "" && !slices.Contains(rec.Settled, o) && !slices.Contains(owed, o) {
				owed = append(owed, o)
			}
		}
		slices.SortFunc(owed, CompareOwed)
		late := []string{}
		for _, slug := range append(rowLate, rec.Late...) {
			if slug != "" && !slices.Contains(rec.Cleared, slug) {
				late = append(late, slug)
			}
		}
		late = slices.Compact(slices.Sorted(slices.Values(late)))
		_, err := tx.Exec(`INSERT INTO securevm_sweeps (install_id, swept_at, removed, others, skipped, done, owed, late) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(install_id) DO UPDATE SET
			removed = `+sweepUnion("removed")+`,
			others = `+sweepUnion("others")+`,
			skipped = `+sweepUnion("skipped")+`,
			done = MAX(securevm_sweeps.done, excluded.done),
			owed = excluded.owed,
			late = excluded.late`,
			rec.InstallID, rec.SweptAt.Unix(), list(strs(rec.Removed)), list(strs(rec.Others)), list(strs(rec.Skipped)), done, list(owed), list(late))
		return err
	})
}

// OweSecureVMSweep adds owed to the owed entries of installID's record, each
// once, and makes a record that is not done when there is none. The sweep
// writes the entries it is about to remove through the services this way
// first, so a process that stops in the middle leaves them to the next one.
func (s *Store) OweSecureVMSweep(installID string, owed []SweepOwed) error {
	return s.RecordSecureVMSweep(SecureVMSweep{InstallID: installID, Owed: owed})
}

// sweepOwedTx runs write in one transaction with installID's owed entries
// and late slugs as the row holds them (none without a row), and commits. A busy database,
// or a write by another process since the read, runs it again.
func (s *Store) sweepOwedTx(installID string, write func(tx *sql.Tx, row []SweepOwed, late []string) error) error {
	return s.retryBusy(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		raw, rawLate := "[]", "[]"
		if err := tx.QueryRow(`SELECT owed, late FROM securevm_sweeps WHERE install_id = ?`, installID).Scan(&raw, &rawLate); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		row, err := parseOwed(raw)
		if err != nil {
			return err
		}
		late, err := parseLate(rawLate)
		if err != nil {
			return err
		}
		if err := write(tx, row, late); err != nil {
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
		rec                                  SecureVMSweep
		at                                   int64
		removed, others, skipped, owed, late string
		done                                 int
	)
	err := s.db.QueryRow(`SELECT install_id, swept_at, removed, others, skipped, done, owed, late FROM securevm_sweeps WHERE install_id = ?`, installID).
		Scan(&rec.InstallID, &at, &removed, &others, &skipped, &done, &owed, &late)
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
	if rec.Late, err = parseLate(late); err != nil {
		return SecureVMSweep{}, false, err
	}
	return rec, true, nil
}

// parseLate reads a row's late slugs. An item that is not a slug is skipped.
func parseLate(raw string) ([]string, error) {
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	var out []string
	for _, item := range items {
		var slug string
		if json.Unmarshal(item, &slug) == nil && slug != "" {
			out = append(out, slug)
		}
	}
	return out, nil
}
