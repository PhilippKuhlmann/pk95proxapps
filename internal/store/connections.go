package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// Connection is a Proxmox server or cluster, reached with an API token.
type Connection struct {
	ID                             int64
	Name, URL, TokenID, TLSMode    string // TLSMode: pin or verify
	Fingerprint, Pin, Pool         string
	Deployments, ActiveDeployments int
	encrypted                      string
}

// HasSecret says whether a token secret is stored.
func (c *Connection) HasSecret() bool { return c.encrypted != "" }

const connectionColumns = `SELECT c.id, c.name, c.url, c.token_id, c.token_secret, c.tls_mode, coalesce(c.fingerprint, ''),
	coalesce(c.pin, ''), coalesce(c.pool, ''),
	(SELECT count(*) FROM deployments d WHERE d.connection_id = c.id),
	(SELECT count(*) FROM deployments d WHERE d.connection_id = c.id AND d.status IN ('queued', 'running', 'removing'))
	FROM connections c `

func scanConnection(row scanner) (*Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.Name, &c.URL, &c.TokenID, &c.encrypted, &c.TLSMode, &c.Fingerprint, &c.Pin, &c.Pool,
		&c.Deployments, &c.ActiveDeployments)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &c, err
}

// Connections are all servers by name.
func (s *Store) Connections(ctx context.Context) ([]*Connection, error) {
	return list(ctx, s.DB, scanConnection, connectionColumns+`ORDER BY c.name, c.id`)
}

func (s *Store) Connection(ctx context.Context, id int64) (*Connection, error) {
	return scanConnection(s.DB.QueryRowContext(ctx, connectionColumns+`WHERE c.id = ?`, id))
}

// ConnectionSecret is the token secret. It goes to Proxmox and nowhere else.
func (s *Store) ConnectionSecret(c *Connection) (string, error) {
	if c.encrypted == "" {
		return "", nil
	}
	return s.Crypt.Decrypt(c.encrypted)
}

// SaveConnection creates the connection (ID 0) or changes it.
func (s *Store) SaveConnection(ctx context.Context, c *Connection, secret string) error {
	encrypted, err := s.Crypt.Encrypt(secret)
	if err != nil {
		return err
	}
	now := DBTime(s.now())
	if c.ID == 0 {
		return s.DB.QueryRowContext(ctx, `INSERT INTO connections (name, url, token_id, token_secret, tls_mode, fingerprint, pin, pool, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), ?, ?) RETURNING id`,
			c.Name, c.URL, c.TokenID, encrypted, c.TLSMode, c.Fingerprint, c.Pin, c.Pool, now, now).Scan(&c.ID)
	}
	return found(s.DB.ExecContext(ctx, `UPDATE connections SET name = ?, url = ?, token_id = ?, token_secret = ?, tls_mode = ?,
		fingerprint = nullif(?, ''), pin = nullif(?, ''), pool = nullif(?, ''), updated_at = ? WHERE id = ?`,
		c.Name, c.URL, c.TokenID, encrypted, c.TLSMode, c.Fingerprint, c.Pin, c.Pool, now, c.ID))
}

// DeleteConnection removes it unless a deployment is using it right now; false = it is in use.
func (s *Store) DeleteConnection(ctx context.Context, id int64) (bool, error) {
	err := found(s.DB.ExecContext(ctx, `DELETE FROM connections WHERE id = ? AND NOT EXISTS (SELECT 1 FROM deployments
		WHERE connection_id = connections.id AND status IN ('queued', 'running', 'removing'))`, id))
	if !errors.Is(err, ErrNotFound) {
		return err == nil, err
	}
	_, err = s.Connection(ctx, id)
	return false, err
}

// ---- network profiles ------------------------------------------------------------------------

// Profile holds the network settings for new containers.
type Profile struct {
	ID                          int64
	Name, Bridge, CIDR, Gateway string
	VLAN                        int // 0 = none
	DNS, SearchDomain           string
	PoolStart, PoolEnd          string
	VMIDPattern                 string // "" = the one from the settings
	Firewall, Default           bool
}

// Prefix is the length of the network's prefix.
func (p *Profile) Prefix() int {
	if _, bits, ok := strings.Cut(p.CIDR, "/"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(bits)); err == nil && n >= 0 {
			return n
		}
	}
	return 32
}

const profileColumns = `SELECT id, name, bridge, coalesce(vlan, 0), cidr, coalesce(gateway, ''), coalesce(dns, ''), coalesce(searchdomain, ''),
	coalesce(pool_start, ''), coalesce(pool_end, ''), coalesce(vmid_pattern, ''), firewall, is_default FROM network_profiles `

func scanProfile(row scanner) (*Profile, error) {
	var p Profile
	err := row.Scan(&p.ID, &p.Name, &p.Bridge, &p.VLAN, &p.CIDR, &p.Gateway, &p.DNS, &p.SearchDomain, &p.PoolStart, &p.PoolEnd,
		&p.VMIDPattern, &p.Firewall, &p.Default)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, err
}

// Profiles are all network profiles: the default one first, then by name.
func (s *Store) Profiles(ctx context.Context) ([]*Profile, error) {
	return list(ctx, s.DB, scanProfile, profileColumns+`ORDER BY is_default DESC, name, id`)
}

func (s *Store) Profile(ctx context.Context, id int64) (*Profile, error) {
	return scanProfile(s.DB.QueryRowContext(ctx, profileColumns+`WHERE id = ?`, id))
}

// SaveProfile creates the profile (ID 0) or changes it. There is one default at most, and the first
// profile is it.
func (s *Store) SaveProfile(ctx context.Context, p *Profile) error {
	now := DBTime(s.now())
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if p.Default {
			if _, err := tx.ExecContext(ctx, `UPDATE network_profiles SET is_default = 0`); err != nil {
				return err
			}
		}
		values := []any{p.Name, p.Bridge, p.VLAN, p.CIDR, p.Gateway, p.DNS, p.SearchDomain, p.PoolStart, p.PoolEnd, p.VMIDPattern,
			p.Firewall, p.Default}
		if p.ID != 0 {
			return found(tx.ExecContext(ctx, `UPDATE network_profiles SET name = ?, bridge = ?, vlan = nullif(?, 0), cidr = ?,
				gateway = nullif(?, ''), dns = nullif(?, ''), searchdomain = nullif(?, ''), pool_start = nullif(?, ''),
				pool_end = nullif(?, ''), vmid_pattern = nullif(?, ''), firewall = ?, is_default = ?, updated_at = ? WHERE id = ?`,
				append(values, now, p.ID)...))
		}
		return tx.QueryRowContext(ctx, `INSERT INTO network_profiles (name, bridge, vlan, cidr, gateway, dns, searchdomain, pool_start,
			pool_end, vmid_pattern, firewall, is_default, created_at, updated_at)
			SELECT ?, ?, nullif(?, 0), ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''), nullif(?, ''), ?,
				? OR NOT EXISTS (SELECT 1 FROM network_profiles), ?, ? RETURNING id, is_default`,
			append(values, now, now)...).Scan(&p.ID, &p.Default)
	})
}

func (s *Store) DeleteProfile(ctx context.Context, id int64) error {
	return found(s.DB.ExecContext(ctx, `DELETE FROM network_profiles WHERE id = ?`, id))
}

// ---- helpers ---------------------------------------------------------------------------------

type scanner interface{ Scan(...any) error }

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func list[T any](ctx context.Context, db queryer, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// found turns a change that hit nothing into ErrNotFound.
func found(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(ErrNotFound, err)
	}
	return nil
}
