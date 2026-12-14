package store

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// Proxies the owner runs copies of services through (internal/proxies). The
// definition holds the proxy's user, password or Tailscale auth key, so it is stored
// encrypted exactly like a credential blob. The state (traffic used, the cap, the
// last exit IP) holds no secret and stays plain JSON.
const proxiesDDL = `
	CREATE TABLE IF NOT EXISTS proxies (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value TEXT NOT NULL,
		state TEXT NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS proxied_copies (
		proxy_id INTEGER NOT NULL,
		slug TEXT NOT NULL,
		stopped_by_cap INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		acknowledged TEXT NOT NULL DEFAULT '',
		stopped_by_owner INTEGER NOT NULL DEFAULT 0,
		tripped INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (proxy_id, slug)
	);
`

// ErrProxyNotFound is returned when an id names no proxy.
var ErrProxyNotFound = errors.New("no such proxy")

// Proxy is one stored proxy, decrypted. Definition and State are the JSON the
// proxies package wrote; the store never reads inside them.
type Proxy struct {
	ID         int64
	Definition []byte
	State      []byte
}

// ProxiedCopy is the record of a copy of a service running through a proxy.
// Acknowledged are the owner's ticks it was added with (proxies.Acknowledgements);
// a copy added before a tick existed has none.
//
// StoppedByOwner is a copy its owner stopped, and Tripped one its tunnel watchdog
// stopped. The app starts again a tunnel that is down while its copy should run, and
// never one of these; the owner's Start clears both.
type ProxiedCopy struct {
	ProxyID        int64
	Slug           string
	StoppedByCap   bool
	StoppedByOwner bool
	Tripped        bool
	Acknowledged   []string
}

// InsertProxy stores a new proxy and returns its id.
func (s *Store) InsertProxy(definition []byte) (int64, error) {
	encrypted, err := s.encrypt(definition)
	if err != nil {
		return 0, err
	}
	res, err := s.execWrite(`
		INSERT INTO proxies(value, state, created_at, updated_at)
		VALUES(?, '{}', datetime('now'), datetime('now'))
	`, encrypted)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// NewProxy is one proxy for InsertProxies: its definition (encrypted on the way in)
// and its first state ("{}" when empty).
type NewProxy struct {
	Definition []byte
	State      []byte
}

// InsertProxies stores several proxies in one transaction and returns their ids in
// order. A pasted list (proxies.ParseImport) is added whole or not at all, so a
// failure part way never leaves half a list to find and remove.
func (s *Store) InsertProxies(items []NewProxy) ([]int64, error) {
	type row struct{ value, state string }
	rows := make([]row, 0, len(items))
	for _, item := range items {
		encrypted, err := s.encrypt(item.Definition)
		if err != nil {
			return nil, err
		}
		state := string(item.State)
		if state == "" {
			state = "{}"
		}
		rows = append(rows, row{encrypted, state})
	}
	var ids []int64
	err := s.retryBusy(func() error {
		ids = ids[:0]
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		for _, r := range rows {
			res, err := tx.Exec(`
				INSERT INTO proxies(value, state, created_at, updated_at)
				VALUES(?, ?, datetime('now'), datetime('now'))
			`, r.value, r.state)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return tx.Commit()
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// UpdateProxyDefinition replaces a proxy's definition.
func (s *Store) UpdateProxyDefinition(id int64, definition []byte) error {
	encrypted, err := s.encrypt(definition)
	if err != nil {
		return err
	}
	return s.oneRow(`UPDATE proxies SET value = ?, updated_at = datetime('now') WHERE id = ?`, encrypted, id)
}

// UpdateProxyState replaces a proxy's state.
func (s *Store) UpdateProxyState(id int64, state []byte) error {
	return s.oneRow(`UPDATE proxies SET state = ?, updated_at = datetime('now') WHERE id = ?`, string(state), id)
}

func (s *Store) oneRow(query string, args ...any) error {
	res, err := s.execWrite(query, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrProxyNotFound
	}
	return nil
}

// ErrProxyInUse is a proxy a copy still runs through, which DeleteProxy keeps.
var ErrProxyInUse = errors.New("a copy still runs through this proxy")

// DeleteProxy drops a proxy no copy record names. The check and the delete are
// one statement, so a copy another Desktop process records at the same time
// (AddProxiedCopy) either keeps the proxy or finds it gone, and never loses
// its record to the delete. ErrProxyInUse is a proxy a record names.
func (s *Store) DeleteProxy(id int64) error {
	res, err := s.execWrite(`DELETE FROM proxies WHERE id = ? AND NOT EXISTS (SELECT 1 FROM proxied_copies WHERE proxy_id = ?)`, id, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if _, found, err := s.GetProxy(id); err != nil {
		return err
	} else if found {
		return ErrProxyInUse
	}
	return ErrProxyNotFound
}

// GetProxy returns one proxy.
func (s *Store) GetProxy(id int64) (Proxy, bool, error) {
	var encrypted, state string
	err := s.db.QueryRow(`SELECT value, state FROM proxies WHERE id = ?`, id).Scan(&encrypted, &state)
	if err == sql.ErrNoRows {
		return Proxy{}, false, nil
	}
	if err != nil {
		return Proxy{}, false, err
	}
	raw, err := s.decrypt(encrypted)
	if err != nil {
		return Proxy{}, false, err
	}
	return Proxy{ID: id, Definition: raw, State: []byte(state)}, true, nil
}

// ListProxies returns every proxy, by id. A definition that fails to decrypt fails
// the whole read rather than vanishing from the list.
func (s *Store) ListProxies() ([]Proxy, error) {
	rows, err := s.db.Query(`SELECT id, value, state FROM proxies ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proxy
	for rows.Next() {
		var id int64
		var encrypted, state string
		if err := rows.Scan(&id, &encrypted, &state); err != nil {
			return nil, err
		}
		raw, err := s.decrypt(encrypted)
		if err != nil {
			return nil, err
		}
		out = append(out, Proxy{ID: id, Definition: raw, State: []byte(state)})
	}
	return out, rows.Err()
}

// SaveProxiedCopy records a copy of slug through a proxy, with the owner's ticks it
// was added with. Adding it again replaces them and clears every stop mark: the
// owner's deploy runs it.
func (s *Store) SaveProxiedCopy(h slughold.HeldSlug, proxyID int64, slug string, acknowledged []string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := s.execWrite(`
		INSERT INTO proxied_copies(proxy_id, slug, stopped_by_cap, created_at, acknowledged)
		VALUES(?, ?, 0, datetime('now'), ?)
		ON CONFLICT(proxy_id, slug) DO UPDATE SET stopped_by_cap = 0, stopped_by_owner = 0, tripped = 0, acknowledged = excluded.acknowledged
	`, proxyID, slug, strings.Join(acknowledged, ","))
	return err
}

// AddProxiedCopy is SaveProxiedCopy of a copy through a proxy that is still
// stored: the check and the write are one statement, so a DeleteProxy in
// another Desktop process lands before it (ErrProxyNotFound) or after it
// (ErrProxyInUse), never in between.
func (s *Store) AddProxiedCopy(h slughold.HeldSlug, proxyID int64, slug string, acknowledged []string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	res, err := s.execWrite(`
		INSERT INTO proxied_copies(proxy_id, slug, stopped_by_cap, created_at, acknowledged)
		SELECT ?, ?, 0, datetime('now'), ? WHERE EXISTS (SELECT 1 FROM proxies WHERE id = ?)
		ON CONFLICT(proxy_id, slug) DO UPDATE SET stopped_by_cap = 0, stopped_by_owner = 0, tripped = 0, acknowledged = excluded.acknowledged
	`, proxyID, slug, strings.Join(acknowledged, ","), proxyID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrProxyNotFound
	}
	return nil
}

// SetProxiedCopyOwnerStopped marks whether the owner stopped a copy.
func (s *Store) SetProxiedCopyOwnerStopped(h slughold.HeldSlug, proxyID int64, slug string, stopped bool) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := s.execWrite(`UPDATE proxied_copies SET stopped_by_owner = ? WHERE proxy_id = ? AND slug = ?`, boolInt(stopped), proxyID, slug)
	return err
}

// SetProxiedCopyTripped records that a copy's tunnel watchdog stopped it. A tripped
// copy is no longer the cap's to start, so its cap mark goes with it.
func (s *Store) SetProxiedCopyTripped(h slughold.HeldSlug, proxyID int64, slug string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := s.execWrite(`UPDATE proxied_copies SET tripped = 1, stopped_by_cap = 0 WHERE proxy_id = ? AND slug = ?`, proxyID, slug)
	return err
}

// ClearProxiedCopyStops clears every stop mark of a copy, after its owner's Start.
func (s *Store) ClearProxiedCopyStops(h slughold.HeldSlug, proxyID int64, slug string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := s.execWrite(`UPDATE proxied_copies SET stopped_by_cap = 0, stopped_by_owner = 0, tripped = 0 WHERE proxy_id = ? AND slug = ?`, proxyID, slug)
	return err
}

// SetProxiedCopyCapped marks whether the cap (rather than the owner) stopped a copy.
func (s *Store) SetProxiedCopyCapped(h slughold.HeldSlug, proxyID int64, slug string, capped bool) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	v := 0
	if capped {
		v = 1
	}
	_, err := s.execWrite(`UPDATE proxied_copies SET stopped_by_cap = ? WHERE proxy_id = ? AND slug = ?`, v, proxyID, slug)
	return err
}

// DeleteProxiedCopy drops one copy record.
func (s *Store) DeleteProxiedCopy(h slughold.HeldSlug, proxyID int64, slug string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := s.execWrite(`DELETE FROM proxied_copies WHERE proxy_id = ? AND slug = ?`, proxyID, slug)
	return err
}

// DeleteProxiedCopiesOf drops every copy record of a service, when it is removed.
func (s *Store) DeleteProxiedCopiesOf(h slughold.HeldSlug, slug string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := s.execWrite(`DELETE FROM proxied_copies WHERE slug = ?`, slug)
	return err
}

// ListProxiedCopies returns the copy records, of one proxy when proxyID > 0.
func (s *Store) ListProxiedCopies(proxyID int64) ([]ProxiedCopy, error) {
	query := `SELECT proxy_id, slug, stopped_by_cap, stopped_by_owner, tripped, acknowledged FROM proxied_copies`
	var args []any
	if proxyID > 0 {
		query += ` WHERE proxy_id = ?`
		args = append(args, proxyID)
	}
	rows, err := s.db.Query(query+` ORDER BY proxy_id, slug`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProxiedCopy
	for rows.Next() {
		var c ProxiedCopy
		var capped, owner, tripped int
		var acks string
		if err := rows.Scan(&c.ProxyID, &c.Slug, &capped, &owner, &tripped, &acks); err != nil {
			return nil, err
		}
		c.StoppedByCap, c.StoppedByOwner, c.Tripped = capped != 0, owner != 0, tripped != 0
		c.Acknowledged = []string{}
		if acks != "" {
			c.Acknowledged = strings.Split(acks, ",")
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
