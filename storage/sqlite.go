package storage

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite" // register the pure-Go SQLite driver
)

// SQLiteStore implements Store backed by a single SQLite file.
type SQLiteStore struct {
	db *sql.DB
}

// NewSQLiteStore opens (or creates) the database at path and applies
// any pending schema migrations.
func NewSQLiteStore(path string) (*SQLiteStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("storage: open %q: %w", path, err)
	}
	// WAL mode gives better concurrent-read performance.
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("storage: WAL pragma: %w", err)
	}
	s := &SQLiteStore{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("storage: migrate: %w", err)
	}
	return s, nil
}

func (s *SQLiteStore) migrate() error {
	const ddl = `
		CREATE TABLE IF NOT EXISTS meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS clients (
			id         TEXT PRIMARY KEY,
			name       TEXT NOT NULL DEFAULT '',
			hostname   TEXT NOT NULL DEFAULT '',
			os         TEXT NOT NULL DEFAULT '',
			public_ip  TEXT NOT NULL DEFAULT '',
			private_ip TEXT NOT NULL DEFAULT '',
			first_seen INTEGER NOT NULL DEFAULT 0,
			last_seen  INTEGER NOT NULL DEFAULT 0
		);

		CREATE TABLE IF NOT EXISTS command_log (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			client_id   TEXT    NOT NULL,
			request_id  TEXT    NOT NULL DEFAULT '',
			direction   TEXT    NOT NULL,
			payload     TEXT    NOT NULL,
			created_at  INTEGER NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_cmdlog_client
			ON command_log(client_id, created_at);
	`
	if _, err := s.db.Exec(ddl); err != nil {
		return err
	}
	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO meta (key, value) VALUES ('schema_version', '1')`,
	)
	return err
}

// ── Clients ────────────────────────────────────────────────────────────

func (s *SQLiteStore) UpsertClient(c ClientRecord) error {
	_, err := s.db.Exec(`
		INSERT INTO clients (id, name, hostname, os, public_ip, private_ip, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name       = excluded.name,
			hostname   = excluded.hostname,
			os         = excluded.os,
			public_ip  = excluded.public_ip,
			private_ip = excluded.private_ip,
			last_seen  = excluded.last_seen
	`, c.ID, c.Name, c.Hostname, c.OS, c.PublicIP, c.PrivateIP, c.FirstSeen, c.LastSeen)
	return err
}

func (s *SQLiteStore) ListKnownClients() ([]ClientRecord, error) {
	rows, err := s.db.Query(`
		SELECT id, name, hostname, os, public_ip, private_ip, first_seen, last_seen
		FROM clients
		ORDER BY last_seen DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ClientRecord
	for rows.Next() {
		var c ClientRecord
		if err := rows.Scan(&c.ID, &c.Name, &c.Hostname, &c.OS,
			&c.PublicIP, &c.PrivateIP, &c.FirstSeen, &c.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) RenameClient(id, newName string) error {
	_, err := s.db.Exec(`UPDATE clients SET name = ? WHERE id = ?`, newName, id)
	return err
}

func (s *SQLiteStore) DeleteClient(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM command_log WHERE client_id = ?`, id); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`DELETE FROM clients WHERE id = ?`, id); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ── Command log ────────────────────────────────────────────────────────

func (s *SQLiteStore) LogCommand(entry LogEntry) error {
	_, err := s.db.Exec(`
		INSERT INTO command_log (client_id, request_id, direction, payload, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, entry.ClientID, entry.RequestID, entry.Direction, entry.Payload, entry.CreatedAt)
	return err
}

// GetCommandLog returns the last `limit` entries in chronological order.
func (s *SQLiteStore) GetCommandLog(clientID string, limit, offset int) ([]LogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	// Sub-query grabs the most-recent N rows, outer query flips them
	// into chronological (oldest-first) order for the terminal view.
	rows, err := s.db.Query(`
		SELECT id, client_id, request_id, direction, payload, created_at
		FROM (
			SELECT id, client_id, request_id, direction, payload, created_at
			FROM command_log
			WHERE client_id = ?
			ORDER BY id DESC
			LIMIT ? OFFSET ?
		)
		ORDER BY id ASC
	`, clientID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.ClientID, &e.RequestID,
			&e.Direction, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}
