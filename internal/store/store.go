package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/google/uuid"
	"modernc.org/sqlite"
)

type Store struct {
	db         *sql.DB
	aead       cipher.AEAD
	accountKey []byte
	// dir is the data folder the store was opened in (Dir).
	dir string

	purgeRunMu       sync.Mutex
	purgeMu          sync.Mutex
	purgeDone        chan struct{}
	retentionWarning string

	// Test-only overrides (zero values use production defaults).
	purgeBudget                   time.Duration
	writeRetryBudget              time.Duration
	purgeNow                      func() time.Time
	purgeAfterDeleteHook          func(ctx context.Context, conn *sql.Conn, deletedIDs *[]int64) error
	scrubAfterReadHook            func()
	dropFleetServiceAfterReadHook func()
}

type Deployment struct {
	Slug        string  `json:"slug"`
	ContainerID string  `json:"containerId"`
	Name        string  `json:"name"`
	Image       string  `json:"image"`
	Status      string  `json:"status"`
	Runtime     string  `json:"runtime"`
	CPUPercent  float64 `json:"cpuPercent"`
	MemoryMB    float64 `json:"memoryMb"`
	// CustomImage is the image the user chose to run instead of the catalog's, or ""
	// when the deployment follows the catalog. Only a deploy writes it (see
	// SetCustomImage); UpsertDeployment leaves it alone, so the runtime refresh that
	// rewrites every row on a timer cannot drop the choice.
	CustomImage string `json:"customImage"`
	// Instances is how many copies of the service the user asked this machine to
	// run (1 for most). Like CustomImage, only a deploy writes it (SetInstances), so
	// the refresh cannot reset it, and a redeploy that does not ask keeps it.
	Instances int `json:"instances"`
	// WalletAddress is the public address of the wallet a service keeps in a seed
	// file (Sia's hostd), "" when it has none or it is not known yet. Only a deploy
	// writes it (SetWalletAddress), as with CustomImage. The phrase that opens the
	// wallet is never stored anywhere in Desktop; this is the address funds are sent
	// to, which is public.
	WalletAddress string `json:"walletAddress"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
	// Generation names this deployment of the slug. Each deploy or restore
	// gives the row a new one (RecordDeployment), over a row that is there
	// too. The refresh, a stop and a start keep it (UpsertDeployment), and
	// give a new one only when they insert the row. A removal that read a
	// row removes only that row (RemoveDeploymentGeneration).
	Generation string `json:"-"`
}

type EarningsRecord struct {
	AccountID string  `json:"-"`
	Platform  string  `json:"platform"`
	Balance   float64 `json:"balance"`
	Currency  string  `json:"currency"`
	Error     string  `json:"error,omitempty"`
	// ErrorKind says what kind of failure Error is, when the collector knows:
	// "auth" means the credentials or address were rejected; "unread" means the
	// login worked but no node could be read; "shape" means the provider refused
	// or changed in a way new credentials cannot fix. Empty for a failure of
	// unknown kind.
	ErrorKind string `json:"errorKind,omitempty"`
	// PoolAddressHash identifies the payout address behind a pool balance.
	// It stays local so history can compare reads from the same address.
	PoolAddressHash string `json:"-"`
	// FxRateUSD is the USD price of one unit of Currency recorded at reading
	// time, or nil when no valid rate was known.
	FxRateUSD *float64 `json:"fxRateUsd,omitempty"`
	CreatedAt string   `json:"createdAt"`
}

type DailyBalance struct {
	AccountID       string
	Platform        string
	Currency        string
	Day             string // "YYYY-MM-DD" (UTC)
	Balance         float64
	PoolAddressHash string
	FxRateUSD       *float64
}

// HealthScore is one service's rolling health over the query window: a 0-100
// Score, the uptime percentage it was blended from, and the raw event counts the
// score penalises. Samples is the number of health_up/health_down datapoints in
// the window; a service with lifecycle events but no samples yet (uptime sampling
// has not run) reports Samples==0 and a Score equal to its event-score, so it is
// not dragged to 0 merely for lacking sampling data.
type HealthScore struct {
	Score         int     `json:"score"`
	UptimePercent float64 `json:"uptimePercent"`
	Samples       int     `json:"samples"`
	Restarts      int     `json:"restarts"`
	Crashes       int     `json:"crashes"`
	Stops         int     `json:"stops"`
}

type FleetDevice struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Endpoint  string   `json:"endpoint"`
	OS        string   `json:"os"`
	Arch      string   `json:"arch"`
	Status    string   `json:"status"`
	Services  []string `json:"services"`
	LastSeen  string   `json:"lastSeen"`
	CreatedAt string   `json:"createdAt"`
	// EgressIP is the public IP the device last reported (system_info.egress_ip), ""
	// when it never did. The LAN fence drops it, so an earner cannot reach that line's
	// port forwards. Kept from the dashboard: only the fence reads it.
	EgressIP string `json:"-"`
}

// Two processes share one data directory more often than it looks — the window
// and the background daemon, a second launch from the installer, a synced folder
// opened on two machines — and SQLite lets only one of them write at a time. The
// loser of that race used to be told "database is locked" straight away and its
// row was simply dropped, so collected earnings quietly went missing.
//
// SQLite's own busy handler is a fixed backoff: it polls at 1, 2, 5 … 100 ms and
// then every 100 ms until the timeout, with no jitter and no queue. A peer that
// writes back to back on a slow disk holds the lock for most of every 100 ms, so
// a waiter on that fixed cadence can wake each time inside the holder's window
// and never get in, however long the timeout. That is what the Windows CI runner
// did: 400 writes took 41 s and two of them timed out behind the other writer.
//
// So the driver's wait is kept short (sqliteDSN) and the store retries the
// whole statement itself with a random pause between attempts (execWrite). Every
// attempt restarts SQLite's dense early polls at a new phase, which is what
// breaks the lock-step; the total wait stays bounded by writeRetryBudget so a
// truly stuck database still surfaces as an error instead of a hang.
//
// The pragmas go in the connection string rather than in PRAGMA statements
// because the pool opens multiple connections (so reads do not block behind a
// write transaction or retention purge) and may replace a broken connection at
// any time; busy_timeout is first so journal_mode(WAL) inherits it on open.
const sqliteDSN = "?_pragma=busy_timeout(250)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"

// writeRetryBudget bounds how long execWrite keeps retrying a busy database. A
// write takes about a millisecond, so this is never reached unless another copy
// of the app is holding the lock for a very long time (a migration, a vacuum, a
// hung process), and then the caller gets the real error back.
const writeRetryBudget = 30 * time.Second

// writeRetryPause is the longest random pause between two attempts.
const writeRetryPause = 50 * time.Millisecond

// execWrite runs a statement that takes the write lock, retrying while SQLite
// reports the database busy. See sqliteDSN for why the retry lives here.
func (s *Store) execWrite(query string, args ...any) (sql.Result, error) {
	var res sql.Result
	err := s.retryBusy(func() error {
		var err error
		res, err = s.db.Exec(query, args...)
		return err
	})
	return res, err
}

// scanWrite is execWrite for a statement that both writes and returns a row
// (INSERT ... RETURNING). It scans into dest under the same retry, so a fresh
// fleet device cannot be lost to a busy lock any more than an earnings row can.
func (s *Store) scanWrite(query string, args []any, dest ...any) error {
	return s.retryBusy(func() error {
		return s.db.QueryRow(query, args...).Scan(dest...)
	})
}

// writeTx runs fn inside one SQLite transaction, retrying on SQLITE_BUSY and
// waiting on any active retention purge via retryBusy. Because s.db.Begin uses
// a deferred BEGIN, read-then-write callers rely on retryBusy retrying
// SQLITE_BUSY_SNAPSHOT (517, primary code 5) when another writer commits first.
func (s *Store) writeTx(fn func(*sql.Tx) error) error {
	return s.retryBusy(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// retryBusy runs op until it returns anything other than SQLITE_BUSY or the
// retry budget is spent, pausing a random slice of writeRetryPause in between.
// Writers wait on an active retention purge gate before starting (and when
// retried on SQLITE_BUSY during a purge) so they wait instead of failing.
func (s *Store) retryBusy(op func() error) error {
	budget := s.writeRetryBudget
	if budget <= 0 {
		budget = writeRetryBudget
	}
	s.waitPurge()
	deadline := time.Now().Add(budget)
	for {
		err := op()
		if !isBusy(err) {
			return err
		}
		if s.waitPurge() {
			deadline = time.Now().Add(budget)
			continue
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(time.Duration(mrand.Int64N(int64(writeRetryPause))))
	}
}

// isBusy reports whether err is SQLite's "database is locked" (SQLITE_BUSY),
// the one error that means "try again", as opposed to a constraint or I/O error.
func isBusy(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code()&0xff == sqliteBusy
}

// sqliteBusy is SQLITE_BUSY, primary result code 5.
const sqliteBusy = 5

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "cashpilot-desktop.db")+sqliteDSN)
	if err != nil {
		return nil, err
	}

	key, err := config.MasterKey(filepath.Dir(dataDir))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	derive := hmac.New(sha256.New, key)
	derive.Write([]byte("desktop/account-lookup/v1"))
	s := &Store{db: db, aead: aead, accountKey: derive.Sum(nil), dir: dataDir}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Dir is the data folder the store was opened in. Every Desktop process on
// this computer opens the same one (config.AppDataDir), so what they must not
// do at once locks a file in it.
func (s *Store) Dir() string { return s.dir }

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) SaveCredentials(slug string, values map[string]string) error {
	return s.SaveCredentialsKeeping(slug, values, "")
}

// SaveCredentialsKeeping stores values for slug. When keepKey is non-empty and
// the previously stored blob still holds a non-empty value for keepKey, it is
// carried over inside the same write transaction so a concurrent ScrubCredential
// cannot have its scrubbed key restored by a stale pre-transaction read.
func (s *Store) SaveCredentialsKeeping(slug string, values map[string]string, keepKey string) error {
	return s.writeCredentials(slug, values, keepKey, false)
}

// DeleteCredentials removes what is stored for slug. Nothing stored is not an error.
func (s *Store) DeleteCredentials(slug string) error {
	return s.writeCredentials(slug, nil, "", true)
}

func (s *Store) writeCredentials(slug string, values map[string]string, keepKey string, del bool) error {
	return s.writeTx(func(tx *sql.Tx) error {
		var previous string
		if err := tx.QueryRow(`
			SELECT COALESCE((SELECT value FROM credentials WHERE slug = ?), '')
		`, slug).Scan(&previous); err != nil {
			return err
		}
		var current map[string]string
		var readErr error
		if previous != "" {
			current, readErr = s.decodeCredentials(previous)
		}
		toStore := values
		if !del && keepKey != "" && readErr == nil && current[keepKey] != "" {
			toStore = make(map[string]string, len(values)+1)
			maps.Copy(toStore, values)
			toStore[keepKey] = current[keepKey]
		}
		var err error
		if del {
			_, err = tx.Exec(`DELETE FROM credentials WHERE slug = ?`, slug)
		} else {
			raw, merr := json.Marshal(toStore)
			if merr != nil {
				return merr
			}
			encrypted, eerr := s.encrypt(raw)
			if eerr != nil {
				return eerr
			}
			_, err = tx.Exec(`
				INSERT INTO credentials(slug, value, updated_at)
				VALUES(?, ?, datetime('now'))
				ON CONFLICT(slug) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at
			`, slug, encrypted)
		}
		if err != nil {
			return err
		}
		// Keep pre-change readings in history without using their currency for
		// new cash-outs. IDs also distinguish changes within the same second.
		if readErr != nil || !maps.Equal(current, toStore) {
			if _, err := tx.Exec(`
				INSERT INTO earnings_currency_cutoffs(platform, after_id)
				SELECT ?, COALESCE(MAX(id), 0) FROM earnings WHERE platform = ?
				ON CONFLICT(platform) DO UPDATE SET after_id = excluded.after_id
			`, slug, slug); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) GetCredentials(slug string) (map[string]string, error) {
	return s.getCredentials(slug, s.db.QueryRow)
}

func (s *Store) getCredentials(slug string, queryRow func(string, ...any) *sql.Row) (map[string]string, error) {
	var encrypted string
	err := queryRow(`SELECT value FROM credentials WHERE slug = ?`, slug).Scan(&encrypted)
	if err == sql.ErrNoRows {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	return s.decodeCredentials(encrypted)
}

func (s *Store) decodeCredentials(encrypted string) (map[string]string, error) {
	raw, err := s.decrypt(encrypted)
	if err != nil {
		return nil, err
	}
	var values map[string]string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	return values, nil
}

// ListCredentialSlugs returns the slug of every service that has saved
// credentials, ordered by slug. collectAll unions this with the deployment set
// so imageless supported services (which never create a deployment row) still
// participate in the scheduled collection cycle.
func (s *Store) ListCredentialSlugs() []string {
	out, err := s.CredentialSlugs()
	if err != nil {
		return nil
	}
	return out
}

// CredentialSlugs is ListCredentialSlugs with its error: the reminders read it,
// and a read that failed is "could not check", never "nothing set up".
func (s *Store) CredentialSlugs() ([]string, error) {
	rows, err := s.db.Query(`SELECT slug FROM credentials ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err == nil {
			out = append(out, slug)
		}
	}
	// A mid-iteration rows error means the read was truncated. Fail closed (return
	// nil, as the query-error path does) rather than a partial slice that looks
	// complete: this list feeds collectAll, so a silent truncation would skip
	// services. Mirrors HealthScores' rows.Err() handling.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// SaveServiceDetail upserts a per-service JSON detail blob keyed by slug. It is a
// generic sidecar to the flat earnings row: any collector can stash a JSON document
// (e.g. the MystNodes per-node earnings breakdown) alongside its balance without
// widening the earnings schema. The blob is stored verbatim — the collector owns its
// shape and the frontend parses it — so this method never inspects detailJSON.
func (s *Store) SaveServiceDetail(slug, detailJSON string) error {
	_, err := s.execWrite(`
		INSERT INTO service_details(slug, detail, updated_at)
		VALUES(?, ?, datetime('now'))
		ON CONFLICT(slug) DO UPDATE SET detail=excluded.detail, updated_at=excluded.updated_at
	`, slug, detailJSON)
	return err
}

// GetServiceDetail returns the stored JSON detail blob for a slug, or "" (and no
// error) when the slug has no detail row yet — an absent detail is a normal state,
// not a failure, mirroring GetCredentials' empty-map-on-ErrNoRows contract.
func (s *Store) GetServiceDetail(slug string) (string, error) {
	var detail string
	err := s.db.QueryRow(`SELECT detail FROM service_details WHERE slug = ?`, slug).Scan(&detail)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return detail, nil
}

// ListServiceDetails returns every stored per-service detail blob keyed by slug, so
// GetAppState can hand the frontend all detail documents in one read. A query or scan
// error yields an empty (non-nil) map rather than failing, matching the best-effort
// intent of the other list methods; callers can always range over the result safely.
func (s *Store) ListServiceDetails() map[string]string {
	out := make(map[string]string)
	rows, err := s.db.Query(`SELECT slug, detail FROM service_details ORDER BY slug`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var slug, detail string
		if err := rows.Scan(&slug, &detail); err == nil {
			out[slug] = detail
		}
	}
	// A truncated read must not masquerade as a complete detail set; on a rows error
	// return the (best-effort) map gathered so far, matching HealthScores.
	if err := rows.Err(); err != nil {
		return out
	}
	return out
}

// UpsertDeployment writes what Desktop reads of a deployment: its status and
// stats after a refresh, a stop or a start. A row that is there keeps its
// generation while dep names the container the row names. A row of another
// container gets a new one: a refresh that lists a container another
// process just made under the slug writes that container under a
// generation no earlier read of the row holds. A new row gets a new one,
// whatever dep carries: a stop that writes back a row another process
// removed since starts a row of its own.
func (s *Store) UpsertDeployment(dep Deployment) error {
	return s.writeDeployment(dep, false)
}

// RecordDeployment writes the row of a container a deploy or a restore just
// made. It always gives the row a new generation, over a row that is there
// too: a removal that read the row before this deploy removes nothing of it
// (RemoveDeploymentGeneration).
func (s *Store) RecordDeployment(dep Deployment) error {
	return s.writeDeployment(dep, true)
}

// writeDeployment is UpsertDeployment, and RecordDeployment with renew.
func (s *Store) writeDeployment(dep Deployment, renew bool) error {
	now := time.Now().UTC()
	if dep.CreatedAt == "" {
		dep.CreatedAt = now.Format(time.RFC3339Nano)
	}
	dep.UpdatedAt = now.Format(time.RFC3339Nano)
	// SET reads the row as it was, so container_id here is the one before
	// this write.
	generation := "CASE WHEN container_id = excluded.container_id THEN generation ELSE excluded.generation END"
	if renew {
		generation = "excluded.generation"
	}
	_, err := s.execWrite(`
		INSERT INTO deployments(slug, container_id, name, image, status, runtime, cpu_percent, memory_mb, created_at, updated_at, generation)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(slug) DO UPDATE SET
			container_id=excluded.container_id,
			name=excluded.name,
			image=excluded.image,
			status=excluded.status,
			runtime=excluded.runtime,
			cpu_percent=excluded.cpu_percent,
			memory_mb=excluded.memory_mb,
			updated_at=excluded.updated_at,
			generation=`+generation+`
	`, dep.Slug, dep.ContainerID, dep.Name, dep.Image, dep.Status, dep.Runtime, dep.CPUPercent, dep.MemoryMB, dep.CreatedAt, dep.UpdatedAt, newGeneration())
	return err
}

// newGeneration is a new Deployment.Generation.
func newGeneration() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// SetCustomImage records the image a deploy of slug used instead of the catalog's,
// or clears it with "". It is kept with the deployment row, so the next redeploy
// finds it there, and removing the service forgets it with the rest of the row.
func (s *Store) SetCustomImage(slug, image string) error {
	_, err := s.execWrite(`UPDATE deployments SET custom_image = ? WHERE slug = ?`, image, slug)
	return err
}

// SetInstances records how many copies of slug a deploy started, so the next
// redeploy that does not say starts the same number.
func (s *Store) SetInstances(slug string, n int) error {
	_, err := s.execWrite(`UPDATE deployments SET instances = ? WHERE slug = ?`, n, slug)
	return err
}

// SetWalletAddress records the public address of the wallet a deploy of slug left in
// its seed file. Like SetCustomImage it is kept with the deployment row, so the
// refresh that rewrites every row on a timer cannot drop it.
func (s *Store) SetWalletAddress(slug, address string) error {
	_, err := s.execWrite(`UPDATE deployments SET wallet_address = ? WHERE slug = ?`, address, slug)
	return err
}

func (s *Store) DeleteDeployment(slug string) error {
	_, err := s.execWrite(`DELETE FROM deployments WHERE slug = ?`, slug)
	return err
}

// RemoveDeploymentGeneration deletes slug's row only while it is generation
// gen, and reports whether it deleted one. A row another process removed,
// or deployed again, since gen was read stays as it is. When it deletes the
// row it marks slug removed (MarkRemoved) in the same transaction, unless a
// row of slug is there again by then: a deploy by another process that
// lands right after the delete keeps no removal mark.
func (s *Store) RemoveDeploymentGeneration(slug, gen string) (bool, error) {
	var deleted bool
	err := s.writeTx(func(tx *sql.Tx) error {
		deleted = false
		res, err := tx.Exec(`DELETE FROM deployments WHERE slug = ? AND generation = ?`, slug, gen)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO removed_services(slug, removed_at)
				SELECT ?, datetime('now') WHERE NOT EXISTS (SELECT 1 FROM deployments WHERE slug = ?)`, slug, slug); err != nil {
				return err
			}
		}
		deleted = n > 0
		return nil
	})
	return deleted, err
}

func (s *Store) GetDeployment(slug string) (Deployment, bool, error) {
	row := s.db.QueryRow(`
		SELECT slug, container_id, name, image, status, runtime, cpu_percent, memory_mb, custom_image, instances, wallet_address, created_at, updated_at, generation
		FROM deployments WHERE slug = ?
	`, slug)
	dep, err := scanDeployment(row)
	if err == sql.ErrNoRows {
		return Deployment{}, false, nil
	}
	if err != nil {
		return Deployment{}, false, err
	}
	return dep, true, nil
}

func (s *Store) ListDeployments() []Deployment {
	out, err := s.readDeployments(false)
	if err != nil {
		return nil
	}
	return out
}

// Deployments is ListDeployments for a check that must not mistake a failed read
// for nothing deployed: it returns the error of the query, of any row, and of the read.
func (s *Store) Deployments() ([]Deployment, error) {
	return s.readDeployments(true)
}

// readDeployments reads every deployment. A row that does not scan is skipped,
// unless strict.
func (s *Store) readDeployments(strict bool) ([]Deployment, error) {
	rows, err := s.db.Query(`
		SELECT slug, container_id, name, image, status, runtime, cpu_percent, memory_mb, custom_image, instances, wallet_address, created_at, updated_at, generation
		FROM deployments ORDER BY slug
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		dep, err := scanDeployment(rows)
		if err != nil {
			if strict {
				return nil, err
			}
			continue
		}
		out = append(out, dep)
	}
	// Fail closed on a truncated read rather than returning a partial list. Mirrors
	// HealthScores' rows.Err() handling.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) RecordEvent(slug, event, detail string) {
	if _, err := s.execWrite(`INSERT INTO runtime_events(slug, event, detail, created_at) VALUES(?, ?, ?, datetime('now'))`, slug, event, detail); err != nil {
		log.Printf("store: record event %s/%s: %v", slug, event, err)
	}
}

func (s *Store) SaveEarnings(record EarningsRecord) (EarningsRecord, error) {
	return saveEarnings(record, s.execWrite)
}

// SaveEarningsIfCredentialsMatch checks and saves in the same transaction. If
// a credential write invalidates the read snapshot, retryBusy rechecks it
// before inserting. This also covers another process sharing the database.
func (s *Store) SaveEarningsIfCredentialsMatch(record EarningsRecord, selector string, matches func(map[string]string) bool) (EarningsRecord, bool, error) {
	var saved EarningsRecord
	matched := false
	err := s.writeTx(func(tx *sql.Tx) error {
		matched = false
		if matches != nil {
			current, err := s.getCredentials(record.Platform, tx.QueryRow)
			if err != nil || !matches(current) {
				return err
			}
		}
		rec := record
		if rec.Error == "" {
			if selector == "" {
				return errors.New("missing account selector for successful balance")
			}
			var err error
			rec.AccountID, err = s.accountID(tx, rec.Platform, selector)
			if err != nil {
				return err
			}
		}
		result, err := saveEarnings(rec, tx.Exec)
		if err != nil {
			return err
		}
		saved, matched = result, true
		return nil
	})
	return saved, matched, err
}

// The index stays on this installation. Only the random UUID is exported.
// Resolve it in the reading transaction, including when retrying a competing writer.
func (s *Store) accountID(tx *sql.Tx, platform, selector string) (string, error) {
	mac := hmac.New(sha256.New, s.accountKey)
	mac.Write([]byte(platform + "\x00" + selector))
	lookup := mac.Sum(nil)
	var id string
	err := tx.QueryRow("SELECT account_id FROM earnings_accounts WHERE platform=? AND lookup=?", platform, lookup).Scan(&id)
	if err != sql.ErrNoRows {
		return id, err
	}
	fresh, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	id = fresh.String()
	_, err = tx.Exec("INSERT INTO earnings_accounts(platform, lookup, account_id) VALUES(?,?,?)", platform, lookup, id)
	return id, err
}

func validFxRate(rate *float64) sql.NullFloat64 {
	if rate == nil || math.IsNaN(*rate) || math.IsInf(*rate, 0) || *rate <= 0 {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *rate, Valid: true}
}

func saveEarnings(record EarningsRecord, exec func(string, ...any) (sql.Result, error)) (EarningsRecord, error) {
	if record.CreatedAt == "" {
		record.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rate := validFxRate(record.FxRateUSD)
	if !rate.Valid {
		record.FxRateUSD = nil
	}
	_, err := exec(`
		INSERT INTO earnings(platform, balance, currency, error, error_kind, created_at, pool_address_hash, fx_rate_usd, account_id)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, record.Platform, record.Balance, record.Currency, record.Error, record.ErrorKind, record.CreatedAt, record.PoolAddressHash, rate, record.AccountID)
	return record, err
}

// ListLatestEarnings returns the most recently written row per platform,
// INCLUDING error rows (the dashboard breakdown and notifications rely on the
// latest row even when it failed). The latest row per platform is chosen by
// MAX(id), not MAX(created_at): created_at is RFC3339Nano whose variable-length
// fraction makes a lexicographic MAX(created_at) mis-order same-second rows
// (e.g. "…:00Z" sorts ABOVE "…:00.5Z" because 'Z' > '.'), so the monotonic
// AUTOINCREMENT id is the deterministic "last written wins" key — matching the
// shape ListDailyBalances already uses.
func (s *Store) ListLatestEarnings() []EarningsRecord {
	rows, err := s.db.Query(`
		SELECT e.platform, e.balance, e.currency, e.error, e.error_kind, e.created_at, e.pool_address_hash, e.fx_rate_usd, e.account_id
		FROM earnings e
		INNER JOIN (
			SELECT platform, MAX(id) AS mx FROM earnings GROUP BY platform
		) latest ON e.id = latest.mx
		ORDER BY e.platform
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []EarningsRecord
	for rows.Next() {
		var record EarningsRecord
		var rate sql.NullFloat64
		if err := rows.Scan(&record.Platform, &record.Balance, &record.Currency, &record.Error, &record.ErrorKind, &record.CreatedAt, &record.PoolAddressHash, &rate, &record.AccountID); err == nil {
			if rate.Valid && !math.IsNaN(rate.Float64) && !math.IsInf(rate.Float64, 0) && rate.Float64 > 0 {
				v := rate.Float64
				record.FxRateUSD = &v
			}
			out = append(out, record)
		}
	}
	// Fail closed on a truncated read rather than returning a partial list that would
	// show wrong dashboard totals. Mirrors HealthScores' rows.Err() handling.
	if err := rows.Err(); err != nil {
		return nil
	}
	return out
}

// LatestSuccessfulEarning returns platform's latest reading that has no error, and
// false when it has none (or the read failed).
func (s *Store) LatestSuccessfulEarning(platform string) (EarningsRecord, bool) {
	var record EarningsRecord
	var rate sql.NullFloat64
	err := s.db.QueryRow(`
		SELECT platform, balance, currency, error, error_kind, created_at, pool_address_hash, fx_rate_usd, account_id
		FROM earnings WHERE platform = ? AND error = '' ORDER BY id DESC LIMIT 1
	`, platform).Scan(&record.Platform, &record.Balance, &record.Currency, &record.Error, &record.ErrorKind, &record.CreatedAt, &record.PoolAddressHash, &rate, &record.AccountID)
	if err != nil {
		return EarningsRecord{}, false
	}
	if rate.Valid && !math.IsNaN(rate.Float64) && !math.IsInf(rate.Float64, 0) && rate.Float64 > 0 {
		v := rate.Float64
		record.FxRateUSD = &v
	}
	return record, true
}

// LatestBalanceCurrency returns the currency of platform's latest successful
// balance for the current account. Pools match the saved address hash. Other
// services only use readings after the last credential change.
func (s *Store) LatestBalanceCurrency(platform string, pool bool, poolAddressHash string) (string, error) {
	var currency string
	err := s.db.QueryRow(`
		SELECT currency FROM earnings
		WHERE platform = ? AND error = '' AND
			CASE WHEN ? THEN pool_address_hash = ?
			ELSE id > COALESCE((SELECT after_id FROM earnings_currency_cutoffs WHERE platform = ?), 0)
			END
		ORDER BY id DESC LIMIT 1
	`, platform, pool, poolAddressHash, platform).Scan(&currency)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return currency, err
}

// ListDailyBalances returns the latest successful balance (rows whose error column
// is empty) for each (platform, account, day) over the last daysBack days. The latest row
// per (platform, account, day) is chosen by MAX(id), not MAX(created_at): created_at is
// stored as RFC3339Nano whose variable-length fraction makes a lexicographic
// MAX(created_at) mis-order same-second rows (e.g. "…:00Z" sorts AFTER "…:00.5Z"
// because 'Z' > '.'), so the monotonic AUTOINCREMENT id is the deterministic
// "last written wins" key.
func (s *Store) ListDailyBalances(daysBack int) []DailyBalance {
	return s.ListDailyBalancesAt(daysBack, time.Now().UTC())
}

// ListDailyBalancesAt is ListDailyBalances with the reporting cutoff derived
// from now (UTC) rather than SQLite's date('now'), so callers that pin a
// reporting clock read the exact same window across UTC midnight.
func (s *Store) ListDailyBalancesAt(daysBack int, now time.Time) []DailyBalance {
	out, err := s.readDailyBalances(daysBack, now, false)
	if err != nil {
		return nil
	}
	return out
}

// DailyBalances is ListDailyBalances for a check that must not mistake a failed
// read for no earnings history: it returns the error of the query, of any row, and
// of the read.
func (s *Store) DailyBalances(daysBack int) ([]DailyBalance, error) {
	return s.readDailyBalances(daysBack, time.Now().UTC(), true)
}

// ListLatestAccountBalances returns each account's latest successful reading,
// however old: an account the owner switched away from keeps its ID visible for
// comparison with a server preview. Rows with no account ID are left out.
func (s *Store) ListLatestAccountBalances() []DailyBalance {
	rows, err := s.db.Query(`
		SELECT e.platform, e.currency, date(e.created_at) AS day, e.balance, e.pool_address_hash, e.fx_rate_usd, e.account_id
		FROM earnings e
		INNER JOIN (
			SELECT MAX(id) AS mx FROM earnings
			WHERE error = '' AND account_id != ''
			GROUP BY platform, account_id
		) latest ON e.id = latest.mx
		ORDER BY e.platform, e.account_id
	`)
	if err != nil {
		return nil
	}
	out, err := scanBalances(rows, false)
	if err != nil {
		return nil
	}
	return out
}

// ListPoolBalances keeps each successful reading so an opening balance and
// later earnings on the same UTC day stay in the correct address period.
func (s *Store) ListPoolBalances(slug string, daysBack int) []DailyBalance {
	return s.ListPoolBalancesAt(slug, daysBack, time.Now().UTC())
}

// ListPoolBalancesAt is ListPoolBalances with the reporting cutoff derived
// from now (UTC) rather than SQLite's date('now').
func (s *Store) ListPoolBalancesAt(slug string, daysBack int, now time.Time) []DailyBalance {
	since := now.UTC().AddDate(0, 0, -daysBack).Format("2006-01-02")
	rows, err := s.db.Query(`
		SELECT platform, currency, date(created_at) AS day, balance, pool_address_hash, fx_rate_usd, account_id
		FROM earnings
		WHERE platform = ? AND error = '' AND date(created_at) >= ?
		ORDER BY day, id
	`, slug, since)
	if err != nil {
		return nil
	}
	out, err := scanBalances(rows, true)
	if err != nil {
		return nil
	}
	return out
}

// ListIncomeDailyReadings returns the closing successful reading per
// (platform, account, UTC day, pool_address_hash) on or before end (or all history when
// end is empty), ordered chronologically. Earlier readings before an export's
// start date are included so the caller can compute the opening baseline.
func (s *Store) ListIncomeDailyReadings(end string) ([]DailyBalance, error) {
	rows, err := s.db.Query(`
		SELECT e.platform, e.currency, date(e.created_at) AS day, e.balance, e.pool_address_hash, e.fx_rate_usd, e.account_id
		FROM earnings e
		JOIN (
			SELECT platform, date(created_at) AS day, pool_address_hash, MAX(id) AS mx
			FROM earnings
			WHERE error = '' AND (? = '' OR date(created_at) <= ?)
			GROUP BY platform, date(created_at), pool_address_hash, account_id
		) latest
			ON e.id = latest.mx
		WHERE e.error = ''
		ORDER BY day ASC, e.platform ASC, e.id ASC
	`, end, end)
	if err != nil {
		return nil, err
	}
	return scanBalances(rows, true)
}

func (s *Store) readDailyBalances(daysBack int, now time.Time, strict bool) ([]DailyBalance, error) {
	since := now.UTC().AddDate(0, 0, -daysBack).Format("2006-01-02")
	rows, err := s.db.Query(`
		SELECT e.platform, e.currency, date(e.created_at) AS day, e.balance, e.pool_address_hash, e.fx_rate_usd, e.account_id
		FROM earnings e
		JOIN (
			SELECT platform, date(created_at) AS day, MAX(id) AS mx
			FROM earnings
			WHERE error = '' AND date(created_at) >= ?
			GROUP BY platform, date(created_at), account_id
		) latest
			ON e.id = latest.mx
		WHERE e.error = ''
		ORDER BY day, e.platform, e.id
	`, since)
	if err != nil {
		return nil, err
	}
	return scanBalances(rows, strict)
}

// scanBalances skips a row that does not scan unless strict.
func scanBalances(rows *sql.Rows, strict bool) ([]DailyBalance, error) {
	defer rows.Close()
	var out []DailyBalance
	for rows.Next() {
		var record DailyBalance
		var rate sql.NullFloat64
		if err := rows.Scan(&record.Platform, &record.Currency, &record.Day, &record.Balance, &record.PoolAddressHash, &rate, &record.AccountID); err != nil {
			if strict {
				return nil, err
			}
			continue
		}
		if rate.Valid && !math.IsNaN(rate.Float64) && !math.IsInf(rate.Float64, 0) && rate.Float64 > 0 {
			v := rate.Float64
			record.FxRateUSD = &v
		}
		out = append(out, record)
	}
	// Fail closed on a truncated read rather than returning a partial series. Mirrors
	// HealthScores' rows.Err() handling.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// HealthScores computes a 0-100 health score per service from the runtime_events
// written over the last `days` days, keyed by slug. It adapts the production
// CashPilot health formula to the Desktop's event vocabulary:
//
//   - event-score: start at 100, then -5 per restart (a "restarted" event), -20
//     per crash (any "*_error" or "missing_from_runtime"), -2 per stop (a
//     "stopped" event); floored at 0 (and capped at 100, a no-op while subtracting).
//   - uptime%: health_up / (health_up + health_down) * 100 over the window, from
//     the per-cycle up/down sampling. Zero samples -> 0.
//   - final score: once there is at least one uptime sample, blend 40% event-score
//     with 60% uptime% (full-precision uptime, as the original does); with NO
//     samples yet the score is the event-score alone, so a service is not punished
//     to 0 merely because sampling has not produced data.
//
// runtime_events.created_at is written as datetime('now') ("YYYY-MM-DD HH:MM:SS",
// UTC), so the window is compared against datetime('now', '-N days') in that same
// format — NOT the RFC3339Nano earnings uses. Only slugs with at least one event
// in the window appear in the returned map.
func (s *Store) HealthScores(days int) map[string]HealthScore {
	rows, err := s.db.Query(`
		SELECT
			slug,
			SUM(CASE WHEN event = 'restarted' THEN 1 ELSE 0 END) AS restarts,
			SUM(CASE WHEN event LIKE '%\_error' ESCAPE '\' OR event = 'missing_from_runtime' THEN 1 ELSE 0 END) AS crashes,
			SUM(CASE WHEN event = 'stopped' THEN 1 ELSE 0 END) AS stops,
			SUM(CASE WHEN event = 'health_up' THEN 1 ELSE 0 END) AS ups,
			SUM(CASE WHEN event = 'health_down' THEN 1 ELSE 0 END) AS downs
		FROM runtime_events
		WHERE strftime('%Y-%m-%dT%H:%M:%f', created_at) >= strftime('%Y-%m-%dT%H:%M:%f', datetime('now', ?))
		GROUP BY slug
	`, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil
	}
	defer rows.Close()

	out := make(map[string]HealthScore)
	for rows.Next() {
		var (
			slug                     string
			restarts, crashes, stops int
			ups, downs               int
		)
		if err := rows.Scan(&slug, &restarts, &crashes, &stops, &ups, &downs); err != nil {
			continue
		}
		samples := ups + downs

		// event-score: 100 minus the weighted penalties, floored at 0.
		hs := HealthScore{
			Score:    clampScore(100 - 5*restarts - 20*crashes - 2*stops),
			Samples:  samples,
			Restarts: restarts,
			Crashes:  crashes,
			Stops:    stops,
		}
		if samples > 0 {
			uptime := float64(ups) / float64(samples) * 100
			hs.UptimePercent = round1(uptime)
			// Blend only once uptime data exists: 40% event-score, 60% uptime%
			// (full-precision uptime, mirroring the original).
			hs.Score = clampScore(int(math.Round(0.4*float64(hs.Score) + 0.6*uptime)))
		}
		out[slug] = hs
	}
	if err := rows.Err(); err != nil {
		// A mid-iteration error means the result may be partial. Health is
		// informational, so return what scored cleanly rather than failing the
		// whole read (matches the best-effort intent of the other list methods).
		return out
	}
	return out
}

// clampScore bounds a health score to the 0-100 range.
func clampScore(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// round1 rounds a percentage to one decimal place for display. The blended score
// deliberately uses the full-precision percentage, not this rounded value.
func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func (s *Store) UpsertFleetDevice(device FleetDevice) (FleetDevice, error) {
	if device.Kind == "" {
		device.Kind = "worker"
	}
	if device.Status == "" {
		device.Status = "offline"
	}
	servicesRaw, err := json.Marshal(device.Services)
	if err != nil {
		return FleetDevice{}, err
	}
	if device.ID > 0 {
		_, err = s.execWrite(`
			UPDATE fleet_devices
			SET name = ?, kind = ?, endpoint = ?, os = ?, arch = ?, status = ?, services = ?, last_seen = ?, updated_at = datetime('now')
			WHERE id = ?
		`, device.Name, device.Kind, device.Endpoint, device.OS, device.Arch, device.Status, string(servicesRaw), device.LastSeen, device.ID)
		return device, err
	}
	// ON CONFLICT(kind, name) mirrors UpsertFleetHeartbeat: with the UNIQUE(kind, name)
	// index, a plain INSERT here would throw a raw "UNIQUE constraint failed" when the
	// manual-add path (App.AddFleetDevice) is given a (kind, name) that already
	// exists. Upserting instead keeps this no-id branch idempotent and consistent
	// with the heartbeat path — refreshing the mutable fields onto the existing row
	// rather than erroring or duplicating.
	err = s.scanWrite(`
		INSERT INTO fleet_devices(name, kind, endpoint, os, arch, status, services, last_seen, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, datetime('now'), datetime('now'))
		ON CONFLICT(kind, name) DO UPDATE SET
			endpoint=excluded.endpoint,
			os=excluded.os,
			arch=excluded.arch,
			status=excluded.status,
			services=excluded.services,
			last_seen=excluded.last_seen,
			updated_at=datetime('now')
		RETURNING id
	`, []any{device.Name, device.Kind, device.Endpoint, device.OS, device.Arch, device.Status, string(servicesRaw), device.LastSeen}, &device.ID)
	if err != nil {
		return FleetDevice{}, err
	}
	return device, nil
}

func (s *Store) UpsertFleetHeartbeat(device FleetDevice) (FleetDevice, error) {
	if device.Name == "" {
		return FleetDevice{}, fmt.Errorf("device name is required")
	}
	if device.Kind == "" {
		device.Kind = "worker"
	}
	if device.Status == "" {
		device.Status = "online"
	}
	if device.LastSeen == "" {
		device.LastSeen = time.Now().UTC().Format(time.RFC3339Nano)
	}
	servicesRaw, err := json.Marshal(device.Services)
	if err != nil {
		return FleetDevice{}, err
	}
	// Single atomic upsert keyed by the UNIQUE(kind, name) index. The old
	// SELECT-then-INSERT raced: two concurrent first-contact heartbeats for the same
	// (kind, name) both missed the SELECT and both INSERTed, producing duplicate
	// devices. ON CONFLICT(kind, name) preserves the existing row's id and created_at
	// and refreshes only the mutable fields — exactly what the prior UPDATE branch did
	// — while RETURNING id yields the row id for both the insert and the update path.
	//
	// An empty egress_ip keeps the stored one: a worker whose lookup failed is still on
	// the same line, and the fence must go on dropping it (web main._fleet_exits).
	err = s.scanWrite(`
		INSERT INTO fleet_devices(name, kind, endpoint, os, arch, status, services, last_seen, egress_ip, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, datetime('now'), datetime('now'))
		ON CONFLICT(kind, name) DO UPDATE SET
			endpoint=excluded.endpoint,
			os=excluded.os,
			arch=excluded.arch,
			status=excluded.status,
			services=excluded.services,
			last_seen=excluded.last_seen,
			egress_ip=CASE WHEN excluded.egress_ip != '' THEN excluded.egress_ip ELSE fleet_devices.egress_ip END,
			updated_at=datetime('now')
		RETURNING id
	`, []any{device.Name, device.Kind, device.Endpoint, device.OS, device.Arch, device.Status, string(servicesRaw), device.LastSeen, device.EgressIP}, &device.ID)
	if err != nil {
		return FleetDevice{}, err
	}
	return device, nil
}

// --- Per-worker fleet keys ---

// HashFleetKey returns the SHA-256 hex digest of a per-worker fleet key. The
// desktop fleet server only verifies inbound heartbeats and issues keys (it never
// calls out to devices), so a one-way hash is sufficient storage at rest.
func HashFleetKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// FleetDeviceKeyState returns the stored per-worker key hash and confirmed flag
// for the device identified by (kind, name). hash is "" when the device has no
// key yet (unenrolled).
func (s *Store) FleetDeviceKeyState(kind, name string) (hash string, confirmed bool, err error) {
	var confirmedInt int
	err = s.db.QueryRow(
		`SELECT api_key_hash, key_confirmed FROM fleet_devices WHERE kind = ? AND name = ?`,
		kind, name,
	).Scan(&hash, &confirmedInt)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return hash, confirmedInt != 0, nil
}

// SetFleetDeviceKey stores a device's per-worker key hash and marks it
// unconfirmed (the device confirms by authenticating with the key later). It
// errors if the device row does not exist, so a caller never hands a client a key
// that was not actually persisted (which would lock that client out).
func (s *Store) SetFleetDeviceKey(kind, name, hash string) error {
	res, err := s.execWrite(
		`UPDATE fleet_devices SET api_key_hash = ?, key_confirmed = 0, updated_at = datetime('now') WHERE kind = ? AND name = ?`,
		hash, kind, name,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("set worker key: no fleet_devices row for (%q, %q)", kind, name)
	}
	return nil
}

// ConfirmFleetDeviceKey marks a device's key confirmed — it has authenticated
// with its own key, so the shared bootstrap key is refused for it from now on.
func (s *Store) ConfirmFleetDeviceKey(kind, name string) error {
	res, err := s.execWrite(
		`UPDATE fleet_devices SET key_confirmed = 1, updated_at = datetime('now') WHERE kind = ? AND name = ?`,
		kind, name,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("confirm worker key: no fleet_devices row for (%q, %q)", kind, name)
	}
	return nil
}

func (s *Store) ListFleetDevices() []FleetDevice {
	out, err := s.readFleetDevices(false)
	if err != nil {
		return nil
	}
	return out
}

// FleetDevices is ListFleetDevices for a check that must not mistake a failed read
// for an empty fleet: it returns the error of the query, of any row, and of the read.
func (s *Store) FleetDevices() ([]FleetDevice, error) {
	return s.readFleetDevices(true)
}

// readFleetDevices reads every fleet device. A row that does not scan is skipped,
// unless strict.
func (s *Store) readFleetDevices(strict bool) ([]FleetDevice, error) {
	rows, err := s.db.Query(`
		SELECT id, name, kind, endpoint, os, arch, status, services, last_seen, created_at, egress_ip
		FROM fleet_devices ORDER BY kind, name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FleetDevice
	for rows.Next() {
		var device FleetDevice
		var servicesRaw string
		if err := rows.Scan(&device.ID, &device.Name, &device.Kind, &device.Endpoint, &device.OS, &device.Arch, &device.Status, &servicesRaw, &device.LastSeen, &device.CreatedAt, &device.EgressIP); err != nil {
			if strict {
				return nil, err
			}
			continue
		}
		if err := json.Unmarshal([]byte(servicesRaw), &device.Services); err != nil {
			if strict {
				return nil, fmt.Errorf("fleet device %s: its service list does not read (%v)", device.Name, err)
			}
			// best-effort: a corrupt services blob just yields no badges
		}
		out = append(out, device)
	}
	// Fail closed on a truncated read rather than returning a partial device list.
	// Mirrors HealthScores' rows.Err() handling.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) DeleteFleetDevice(id int64) error {
	_, err := s.execWrite(`DELETE FROM fleet_devices WHERE id = ?`, id)
	return err
}

// SweepStaleFleetDevices ages fleet devices out of the online set as heartbeats stop
// arriving, mirroring production CashPilot's device lifecycle: a device whose last_seen
// is older than offlineAfter is flipped to "offline" (the ~180s / 3-missed-heartbeat
// grace), and one already "offline" whose last_seen is older than reapAfter is deleted
// (the ~1h reap). It returns how many rows were offlined and how many were reaped.
//
// last_seen is compared in fixed-width UTC via strftime('%Y-%m-%dT%H:%M:%f', ...),
// so RFC3339, RFC3339Nano, and offset timestamps order chronologically. A
// non-timestamp placeholder such as AddFleetDevice's "not connected yet" yields
// NULL from strftime and never matches, so a never-connected device is never swept.
//
// mobileOfflineAfter applies to kind "mobile": a phone reports from Android's
// WorkManager, whose shortest period is 15 minutes, so the workers' grace would
// show it offline between two ordinary reports.
func (s *Store) SweepStaleFleetDevices(offlineAfter, mobileOfflineAfter, reapAfter time.Duration) (offlined int64, reaped int64, err error) {
	now := time.Now().UTC()
	offlineCutoff := now.Add(-offlineAfter).Format(time.RFC3339)
	mobileCutoff := now.Add(-mobileOfflineAfter).Format(time.RFC3339)
	reapCutoff := now.Add(-reapAfter).Format(time.RFC3339)

	err = s.writeTx(func(tx *sql.Tx) error {
		offlined, reaped = 0, 0
		offRes, err := tx.Exec(`
			UPDATE fleet_devices SET status = 'offline', updated_at = datetime('now')
			WHERE status != 'offline'
			  AND ((kind = 'mobile' AND strftime('%Y-%m-%dT%H:%M:%f', last_seen) < strftime('%Y-%m-%dT%H:%M:%f', ?))
			    OR (kind != 'mobile' AND strftime('%Y-%m-%dT%H:%M:%f', last_seen) < strftime('%Y-%m-%dT%H:%M:%f', ?)))
		`, mobileCutoff, offlineCutoff)
		if err != nil {
			return err
		}
		offlined, _ = offRes.RowsAffected()

		reapRes, err := tx.Exec(`
			DELETE FROM fleet_devices
			WHERE status = 'offline'
			  AND strftime('%Y-%m-%dT%H:%M:%f', last_seen) < strftime('%Y-%m-%dT%H:%M:%f', ?)
		`, reapCutoff)
		if err != nil {
			return err
		}
		reaped, _ = reapRes.RowsAffected()
		return nil
	})
	return offlined, reaped, err
}

// EffectiveFleetStatus returns the status a fleet device should DISPLAY given how long
// ago it last checked in. It is the read-path sibling of SweepStaleFleetDevices' SQL:
// an "online" device whose lastSeen is older than threshold is shown as "offline"
// immediately, so the Fleet view is accurate between scheduler ticks without the read
// path ever mutating storage. lastSeen is parsed as RFC3339 (the format the heartbeat
// writes); a value that does not parse (e.g. AddFleetDevice's "not connected yet", or
// an empty last_seen) leaves the status unchanged, as does any non-"online" status.
func EffectiveFleetStatus(status, lastSeen string, threshold time.Duration) string {
	if status != "online" {
		return status
	}
	seen, err := time.Parse(time.RFC3339, lastSeen)
	if err != nil {
		return status
	}
	if time.Since(seen) > threshold {
		return "offline"
	}
	return status
}

type scanner interface {
	Scan(dest ...any) error
}

func scanDeployment(row scanner) (Deployment, error) {
	var dep Deployment
	err := row.Scan(&dep.Slug, &dep.ContainerID, &dep.Name, &dep.Image, &dep.Status, &dep.Runtime, &dep.CPUPercent, &dep.MemoryMB, &dep.CustomImage, &dep.Instances, &dep.WalletAddress, &dep.CreatedAt, &dep.UpdatedAt, &dep.Generation)
	if err != nil {
		return Deployment{}, err
	}
	return dep, nil
}

func (s *Store) migrate() error {
	_, err := s.execWrite(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE IF NOT EXISTS credentials (
			slug TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS service_details (
			slug TEXT PRIMARY KEY,
			detail TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS deployments (
			slug TEXT PRIMARY KEY,
			container_id TEXT NOT NULL,
			name TEXT NOT NULL,
			image TEXT NOT NULL,
			status TEXT NOT NULL,
			runtime TEXT NOT NULL,
			cpu_percent REAL NOT NULL DEFAULT 0,
			memory_mb REAL NOT NULL DEFAULT 0,
			custom_image TEXT NOT NULL DEFAULT '',
			instances INTEGER NOT NULL DEFAULT 1,
			wallet_address TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			generation TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE IF NOT EXISTS earnings_imports (
			target TEXT NOT NULL,
			client TEXT NOT NULL,
			through_id INTEGER NOT NULL,
			PRIMARY KEY(target, client)
		);
		CREATE TABLE IF NOT EXISTS earnings_accounts (
			platform TEXT NOT NULL,
			lookup BLOB NOT NULL,
			account_id TEXT NOT NULL UNIQUE,
			PRIMARY KEY(platform, lookup)
		);
		CREATE TABLE IF NOT EXISTS earnings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			platform TEXT NOT NULL,
			balance REAL NOT NULL,
			currency TEXT NOT NULL,
			error TEXT NOT NULL DEFAULT '',
			error_kind TEXT NOT NULL DEFAULT '',
			pool_address_hash TEXT NOT NULL DEFAULT '',
			account_id TEXT NOT NULL DEFAULT '',
			fx_rate_usd REAL,
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_earnings_platform_created ON earnings(platform, created_at);
		CREATE TABLE IF NOT EXISTS earnings_currency_cutoffs (
			platform TEXT PRIMARY KEY,
			after_id INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS runtime_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			slug TEXT NOT NULL,
			event TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_runtime_events_slug_created ON runtime_events(slug, created_at);
		CREATE TABLE IF NOT EXISTS fleet_devices (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			endpoint TEXT NOT NULL DEFAULT '',
			os TEXT NOT NULL DEFAULT '',
			arch TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'offline',
			services TEXT NOT NULL DEFAULT '[]',
			last_seen TEXT NOT NULL DEFAULT '',
			api_key_hash TEXT NOT NULL DEFAULT '',
			key_confirmed INTEGER NOT NULL DEFAULT 0,
			egress_ip TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		-- Forward-only, idempotent: collapse any pre-existing duplicate (kind, name)
		-- fleet_devices rows (which the old racy SELECT-then-INSERT UpsertFleetHeartbeat
		-- could produce) down to the single most-recently-seen row BEFORE adding the
		-- unique index — adding it to a table that already holds duplicates would fail.
		-- "Most-recently-seen" is the greatest last_seen (tie-broken by the highest id,
		-- the last row written), so the row heartbeats have been refreshing survives.
		DELETE FROM fleet_devices
		WHERE id NOT IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (
					PARTITION BY kind, name ORDER BY strftime('%Y-%m-%dT%H:%M:%f', last_seen) DESC, id DESC
				) AS rn
				FROM fleet_devices
			) WHERE rn = 1
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_fleet_devices_kind_name ON fleet_devices(kind, name);
	`)
	if err != nil {
		return err
	}
	if _, err := s.execWrite(payoutsSchema); err != nil {
		return err
	}
	// Forward-only column additions for existing tables (per-worker fleet keys, the
	// chosen image, the number of copies). SQLite has no "ADD COLUMN IF NOT EXISTS", so guard each ALTER;
	// a fresh DB already has the columns from CREATE TABLE above, so this is a no-op.
	for _, col := range []struct{ table, name, ddl string }{
		{"fleet_devices", "api_key_hash", "ALTER TABLE fleet_devices ADD COLUMN api_key_hash TEXT NOT NULL DEFAULT ''"},
		{"fleet_devices", "key_confirmed", "ALTER TABLE fleet_devices ADD COLUMN key_confirmed INTEGER NOT NULL DEFAULT 0"},
		{"deployments", "custom_image", "ALTER TABLE deployments ADD COLUMN custom_image TEXT NOT NULL DEFAULT ''"},
		{"deployments", "instances", "ALTER TABLE deployments ADD COLUMN instances INTEGER NOT NULL DEFAULT 1"},
		{"earnings", "account_id", "ALTER TABLE earnings ADD COLUMN account_id TEXT NOT NULL DEFAULT ''"},
		{"earnings", "error_kind", "ALTER TABLE earnings ADD COLUMN error_kind TEXT NOT NULL DEFAULT ''"},
		{"earnings", "pool_address_hash", "ALTER TABLE earnings ADD COLUMN pool_address_hash TEXT NOT NULL DEFAULT ''"},
		{"earnings", "fx_rate_usd", "ALTER TABLE earnings ADD COLUMN fx_rate_usd REAL"},
		{"fleet_devices", "egress_ip", "ALTER TABLE fleet_devices ADD COLUMN egress_ip TEXT NOT NULL DEFAULT ''"},
		{"deployments", "wallet_address", "ALTER TABLE deployments ADD COLUMN wallet_address TEXT NOT NULL DEFAULT ''"},
		// What a lead needs to command a worker (fleet_commands.go).
		{"fleet_devices", "api_key_enc", "ALTER TABLE fleet_devices ADD COLUMN api_key_enc TEXT NOT NULL DEFAULT ''"},
		{"fleet_devices", "report", "ALTER TABLE fleet_devices ADD COLUMN report TEXT NOT NULL DEFAULT ''"},
		// Deployment.Generation.
		{"deployments", "generation", "ALTER TABLE deployments ADD COLUMN generation TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.addColumnIfMissing(col.table, col.name, col.ddl); err != nil {
			return err
		}
	}
	// A row from before Deployment.Generation, or one an older build inserted,
	// gets one now. Only such a row has none.
	if _, err = s.execWrite(`UPDATE deployments SET generation = lower(hex(randomblob(8))) WHERE generation = ''`); err != nil {
		return err
	}
	if _, err = s.execWrite(stateBackupsDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(exportedBackupsDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(restoreHoldsDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(customServicesDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(proxiesDDL); err != nil {
		return err
	}
	// After proxiesDDL, which makes the table on a new database. A copy recorded
	// before this column has no ticks (services.copyTickRefusal).
	for _, col := range []struct{ name, ddl string }{
		{"acknowledged", `ALTER TABLE proxied_copies ADD COLUMN acknowledged TEXT NOT NULL DEFAULT ''`},
		// A copy recorded before these has no stop mark: its tunnel has Docker's
		// unless-stopped, which keeps the owner's stop itself (runtime sidecarCreate).
		{"stopped_by_owner", `ALTER TABLE proxied_copies ADD COLUMN stopped_by_owner INTEGER NOT NULL DEFAULT 0`},
		{"tripped", `ALTER TABLE proxied_copies ADD COLUMN tripped INTEGER NOT NULL DEFAULT 0`},
	} {
		if err := s.addColumnIfMissing("proxied_copies", col.name, col.ddl); err != nil {
			return err
		}
	}
	if _, err = s.execWrite(routesDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(pendingDeviceLinksDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(obligationStateDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(obligationAnchorsDDL); err != nil {
		return err
	}
	if err = s.migrateRemovedServices(); err != nil {
		return err
	}
	if _, err = s.execWrite(imageUpdatesDDL); err != nil {
		return err
	}
	if _, err = s.execWrite(securevmSweepsDDL); err != nil {
		return err
	}
	// Whether a sweep finished, and what it still owes the services
	// (securevm_sweeps.go); a table made before them has neither. Not done
	// is the default, so such a record's sweep runs again.
	if err := s.addColumnIfMissing("securevm_sweeps", "done", `ALTER TABLE securevm_sweeps ADD COLUMN done INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("securevm_sweeps", "owed", `ALTER TABLE securevm_sweeps ADD COLUMN owed TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	// The slugs a sweep left a copy of (securevm_sweeps.go); none before it.
	if err := s.addColumnIfMissing("securevm_sweeps", "late", `ALTER TABLE securevm_sweeps ADD COLUMN late TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	if _, err = s.execWrite(securevmPlacementsDDL); err != nil {
		return err
	}
	if err := s.migrateUsage(); err != nil {
		return err
	}
	return s.migrateActivity()
}

// isSafeSQLIdentifier allows only ^[A-Za-z_][A-Za-z0-9_]*$ — a plain SQL identifier
// safe to interpolate where bound parameters are not accepted (e.g. PRAGMA).
func isSafeSQLIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// addColumnIfMissing runs ddl, an ALTER TABLE that adds column to table,
// when table has no such column. Two processes can open the same store at
// once, the window and the --daemon helper, and both can find the column
// missing. An ALTER that fails is no error when the column is there after
// all: the other process added it.
func (s *Store) addColumnIfMissing(table, column, ddl string) error {
	has, err := s.columnExists(table, column)
	if err != nil || has {
		return err
	}
	if _, err := s.execWrite(ddl); err != nil {
		if has, recheck := s.columnExists(table, column); recheck == nil && has {
			return nil
		}
		return err
	}
	return nil
}

// columnExists reports whether table has a column of the given name. Callers pass
// a trusted constant table name; PRAGMA cannot use bound parameters, so the name is
// interpolated — the identifier guard keeps a future untrusted caller from injecting.
func (s *Store) columnExists(table, column string) (bool, error) {
	if !isSafeSQLIdentifier(table) {
		return false, fmt.Errorf("columnExists: unsafe table identifier %q", table)
	}
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) encrypt(raw []byte) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := s.aead.Seal(nonce, nonce, raw, nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func (s *Store) decrypt(encoded string) ([]byte, error) {
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	if len(sealed) < s.aead.NonceSize() {
		return nil, fmt.Errorf("encrypted payload too short")
	}
	nonce := sealed[:s.aead.NonceSize()]
	ciphertext := sealed[s.aead.NonceSize():]
	return s.aead.Open(nil, nonce, ciphertext, nil)
}
