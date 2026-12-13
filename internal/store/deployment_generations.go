package store

import (
	"database/sql"
	"errors"
	"strings"
)

// A removal of one generation of a service (RemoveOnEngine) must never take
// what a later deploy made, by another Desktop process, in the middle of the
// removal. A check of the row right before each delete would still leave the
// time between the check and the delete. So what the removal takes is decided
// by ownership instead, which no later deploy can change:
//
//   - A deploy picks its generation before it makes anything (NewGeneration),
//     labels every container it makes with it (runtime.LabelGeneration), and
//     records the row with it (RecordDeployment). A proxied copy is labelled
//     with the generation of the row it was added beside, and its record
//     carries it too (SaveProxiedCopyAt).
//   - Each slug keeps the set of generations its row has had, written in the
//     transaction that gives the row a generation. The removal reads that set
//     with the row (DeploymentSnapshot), and takes only containers labelled
//     with one of them. A deploy that records its row after that read has a
//     generation the set does not hold, so its containers stay, whenever they
//     are made. Containers of older generations that a deploy left behind (a
//     copy it could not replace or scale away) are in the set, and go.
//   - The row and the proxied copies' records go in one transaction that runs
//     only while the slug's revision is the one read with the set
//     (RemoveDeploymentGenerationAt). A proxied copy added beside the same
//     generation after the read moves the revision when it saves its record,
//     so the row and that record stay with the copy.
//
// A container with no generation label was made by an older Desktop. It
// counts as the removal's only while the row still names the generation the
// removal read, checked right before it goes: that window closes once every
// container is labelled, at the service's next deploy.
//
// The set grows by one row per deploy, and goes with the row when a removal
// takes it: RemoveDeploymentGenerationAt and the Remove button's
// DeleteDeployment clear it in the transaction of the delete. A refresh that
// drops a row whose container is gone (DeleteDeploymentAt) keeps it, so a
// later removal still owns the copies such a deploy left.
const deploymentGenerationsDDL = `
	CREATE TABLE IF NOT EXISTS deployment_generations (
		slug TEXT NOT NULL,
		generation TEXT NOT NULL,
		PRIMARY KEY (slug, generation)
	);
`

// recordGenerationSQL adds a generation to the slug's set.
const recordGenerationSQL = `INSERT OR IGNORE INTO deployment_generations(slug, generation) VALUES(?, ?)`

// ErrRowMoved is a write refused because the slug's row is gone, or names
// another generation, since the caller read it.
var ErrRowMoved = errors.New("the service was removed, or deployed again, since it was read")

// DeploymentSnapshot is slug's row, its revision and the set of generations
// its row has had, read in one transaction, for a removal of one generation.
func (s *Store) DeploymentSnapshot(slug string) (Deployment, int64, map[string]bool, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Deployment{}, 0, nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var rev int64
	row := tx.QueryRow(`
		SELECT d.slug, d.container_id, d.name, d.image, d.status, d.runtime, d.cpu_percent, d.memory_mb, d.custom_image, d.instances, d.wallet_address, d.created_at, d.updated_at, d.generation,
			COALESCE(r.revision, 0)
		FROM deployments d LEFT JOIN deployment_revisions r ON r.slug = d.slug
		WHERE d.slug = ?
	`, slug)
	dep, err := scanDeployment(withRevision{row, &rev})
	if errors.Is(err, sql.ErrNoRows) {
		return Deployment{}, 0, nil, false, nil
	}
	if err != nil {
		return Deployment{}, 0, nil, false, err
	}
	rows, err := tx.Query(`SELECT generation FROM deployment_generations WHERE slug = ?`, slug)
	if err != nil {
		return Deployment{}, 0, nil, false, err
	}
	defer rows.Close()
	gens := map[string]bool{dep.Generation: true}
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return Deployment{}, 0, nil, false, err
		}
		gens[g] = true
	}
	if err := rows.Err(); err != nil {
		return Deployment{}, 0, nil, false, err
	}
	return dep, rev, gens, true, nil
}

// RemoveDeploymentGenerationAt is RemoveDeploymentGeneration while slug's
// revision is still rev, the one DeploymentSnapshot read with gens. With the
// row it deletes the records of slug's proxied copies added under one of
// gens, or before records carried a generation, and slug's generations, and
// marks slug removed, all in one transaction. A row changed since, or a proxied copy recorded since,
// keeps everything as it is, and it reports false.
func (s *Store) RemoveDeploymentGenerationAt(slug, gen string, rev int64, gens map[string]bool) (bool, error) {
	var deleted bool
	err := s.inTx(func(tx *sql.Tx) error {
		deleted = false
		if ok, err := revisionIs(tx, slug, rev); err != nil || !ok {
			return err
		}
		res, err := tx.Exec(`DELETE FROM deployments WHERE slug = ? AND generation = ?`, slug, gen)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		owned := []any{slug, ""}
		for g := range gens {
			owned = append(owned, g)
		}
		if _, err := tx.Exec(`DELETE FROM proxied_copies WHERE slug = ? AND generation IN (?`+strings.Repeat(", ?", len(owned)-2)+`)`, owned...); err != nil {
			return err
		}
		// At the snapshot's revision the set is the snapshot's: a generation
		// recorded since would have moved the revision. It goes with the row.
		if _, err := tx.Exec(`DELETE FROM deployment_generations WHERE slug = ?`, slug); err != nil {
			return err
		}
		if _, err := tx.Exec(bumpRevisionSQL, slug); err != nil {
			return err
		}
		// No mark once a row of slug is there again, as RemoveDeploymentGeneration.
		if _, err := tx.Exec(`INSERT OR REPLACE INTO removed_services(slug, removed_at)
			SELECT ?, datetime('now') WHERE NOT EXISTS (SELECT 1 FROM deployments WHERE slug = ?)`, slug, slug); err != nil {
			return err
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// SaveProxiedCopyAt is SaveProxiedCopy for a copy added beside slug's row of
// generation gen, which labels the copy's containers: the record carries gen,
// and it is saved only while the row is still generation gen, or it fails
// with ErrRowMoved. It moves slug's revision, so a removal that read the
// row before it keeps the row and this record (RemoveDeploymentGenerationAt).
func (s *Store) SaveProxiedCopyAt(proxyID int64, slug string, acknowledged []string, gen string) error {
	return s.inTx(func(tx *sql.Tx) error {
		var now string
		err := tx.QueryRow(`SELECT generation FROM deployments WHERE slug = ?`, slug).Scan(&now)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && now != gen) {
			return ErrRowMoved
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`
			INSERT INTO proxied_copies(proxy_id, slug, stopped_by_cap, created_at, acknowledged, generation)
			VALUES(?, ?, 0, datetime('now'), ?, ?)
			ON CONFLICT(proxy_id, slug) DO UPDATE SET stopped_by_cap = 0, stopped_by_owner = 0, tripped = 0, acknowledged = excluded.acknowledged, generation = excluded.generation
		`, proxyID, slug, strings.Join(acknowledged, ","), gen); err != nil {
			return err
		}
		_, err = tx.Exec(bumpRevisionSQL, slug)
		return err
	})
}
