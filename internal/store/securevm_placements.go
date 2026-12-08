package store

import (
	"database/sql"
	"errors"
	"time"
)

// securevmPlacementsDDL is Desktop's own record of the earners it put in the
// Linux Secure VM (docs/design/secure-linux-vm.md, "Placing an earner"). It
// is bookkeeping for the page: the gate keys on root's install.json, never on
// this table. Forward-only: a new table, nothing existing is touched.
const securevmPlacementsDDL = `
	CREATE TABLE IF NOT EXISTS securevm_placements (
		slug TEXT PRIMARY KEY,
		state TEXT NOT NULL CHECK (state IN ('deploying', 'placed', 'removing')),
		install_id TEXT NOT NULL,
		sent_at INTEGER,
		container_id TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT (datetime('now'))
	);
`

// Placement states.
const (
	PlacementDeploying = "deploying"
	PlacementPlaced    = "placed"
	PlacementRemoving  = "removing"
)

// SecureVMPlacement is one earner Desktop placed, or is placing, in the VM.
// SentAt is when the last deploy went out; zero when none did.
type SecureVMPlacement struct {
	Slug        string
	State       string
	InstallID   string
	ContainerID string
	SentAt      time.Time
	UpdatedAt   time.Time
}

// UpsertSecureVMPlacement writes p's record, replacing any record of its slug.
// A state the table does not know is refused.
func (s *Store) UpsertSecureVMPlacement(p SecureVMPlacement) error {
	var sent any
	if !p.SentAt.IsZero() {
		sent = p.SentAt.Unix()
	}
	_, err := s.execWrite(`INSERT INTO securevm_placements (slug, state, install_id, sent_at, container_id, updated_at)
		VALUES (?, ?, ?, ?, ?, datetime('now'))
		ON CONFLICT(slug) DO UPDATE SET state = excluded.state, install_id = excluded.install_id,
		sent_at = excluded.sent_at, container_id = excluded.container_id, updated_at = excluded.updated_at`,
		p.Slug, p.State, p.InstallID, sent, p.ContainerID)
	return err
}

const placementColumns = `slug, state, install_id, sent_at, container_id, updated_at`

func scanPlacement(row interface{ Scan(...any) error }) (SecureVMPlacement, error) {
	var (
		p       SecureVMPlacement
		sent    sql.NullInt64
		updated string
	)
	if err := row.Scan(&p.Slug, &p.State, &p.InstallID, &sent, &p.ContainerID, &updated); err != nil {
		return SecureVMPlacement{}, err
	}
	if sent.Valid {
		p.SentAt = time.Unix(sent.Int64, 0)
	}
	if t, err := time.Parse(time.DateTime, updated); err == nil {
		p.UpdatedAt = t.UTC()
	}
	return p, nil
}

// GetSecureVMPlacement is slug's record, and whether there is one.
func (s *Store) GetSecureVMPlacement(slug string) (SecureVMPlacement, bool, error) {
	p, err := scanPlacement(s.db.QueryRow(`SELECT `+placementColumns+` FROM securevm_placements WHERE slug = ?`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return SecureVMPlacement{}, false, nil
	}
	if err != nil {
		return SecureVMPlacement{}, false, err
	}
	return p, true, nil
}

// ListSecureVMPlacements is every record, by slug.
func (s *Store) ListSecureVMPlacements() ([]SecureVMPlacement, error) {
	rows, err := s.db.Query(`SELECT ` + placementColumns + ` FROM securevm_placements ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SecureVMPlacement
	for rows.Next() {
		p, err := scanPlacement(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeleteSecureVMPlacement drops slug's record. No record is no error.
func (s *Store) DeleteSecureVMPlacement(slug string) error {
	_, err := s.execWrite(`DELETE FROM securevm_placements WHERE slug = ?`, slug)
	return err
}

// ClearSecureVMPlacements drops every record of another install than
// keepInstallID; "" drops them all. It returns how many went.
func (s *Store) ClearSecureVMPlacements(keepInstallID string) (int64, error) {
	var (
		res sql.Result
		err error
	)
	if keepInstallID == "" {
		res, err = s.execWrite(`DELETE FROM securevm_placements`)
	} else {
		res, err = s.execWrite(`DELETE FROM securevm_placements WHERE install_id <> ?`, keepInstallID)
	}
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
