// Package store persists device capability profiles and stream-session logs
// to a local SQLite database (docs/SPEC.md §7.3, §7.4). Data stays on the PC.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mycam/mycam/internal/control"
	_ "modernc.org/sqlite" // pure-Go driver, no cgo
)

// Store is the SQLite-backed profile store.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
		return nil, fmt.Errorf("store: journal mode: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	return &Store{db: db}, nil
}

const schema = `
CREATE TABLE IF NOT EXISTS profiles (
	fingerprint TEXT PRIMARY KEY,
	manufacturer TEXT NOT NULL DEFAULT '',
	model        TEXT NOT NULL DEFAULT '',
	report       TEXT NOT NULL,          -- JSON capability report
	last_seen    INTEGER NOT NULL,       -- unix ms
	created_at   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS stream_sessions (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	fingerprint  TEXT NOT NULL DEFAULT '',
	camera_id    TEXT NOT NULL DEFAULT '',
	resolution   TEXT NOT NULL DEFAULT '',
	fps          INTEGER NOT NULL DEFAULT 0,
	codec        TEXT NOT NULL DEFAULT '',
	bitrate      INTEGER NOT NULL DEFAULT 0,
	stabilization INTEGER NOT NULL DEFAULT 0,
	hdr          INTEGER NOT NULL DEFAULT 0,
	focus_mode   TEXT NOT NULL DEFAULT '',
	exposure_mode TEXT NOT NULL DEFAULT '',
	outcome      TEXT NOT NULL DEFAULT 'SUCCESS',
	duration_ms  INTEGER NOT NULL DEFAULT 0,
	created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_stream_sessions_fingerprint ON stream_sessions(fingerprint);
`

// UpsertProfile stores (or refreshes) a capability report keyed by device
// fingerprint. Reports without a fingerprint are ignored.
func (s *Store) UpsertProfile(r *control.CapabilityReport) error {
	if r.Device.Fingerprint == "" {
		return nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	_, err = s.db.Exec(`
		INSERT INTO profiles (fingerprint, manufacturer, model, report, last_seen, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO UPDATE SET
			manufacturer = excluded.manufacturer,
			model        = excluded.model,
			report       = excluded.report,
			last_seen    = excluded.last_seen
	`, r.Device.Fingerprint, r.Device.Manufacturer, r.Device.Model, string(raw), now, now)
	if err != nil {
		return fmt.Errorf("store: upsert profile: %w", err)
	}
	return nil
}

// Profile returns the stored report for a fingerprint.
func (s *Store) Profile(fingerprint string) (*control.CapabilityReport, error) {
	var raw string
	err := s.db.QueryRow(`SELECT report FROM profiles WHERE fingerprint = ?`, fingerprint).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r control.CapabilityReport
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// LogStream records one completed stream session for self-learning.
func (s *Store) LogStream(e StreamEvent) error {
	res := fmt.Sprintf("%dx%d", e.Width, e.Height)
	stabilization := 0
	if e.Stabilization {
		stabilization = 1
	}
	hdr := 0
	if e.HDR {
		hdr = 1
	}
	_, err := s.db.Exec(`
		INSERT INTO stream_sessions
			(fingerprint, camera_id, resolution, fps, codec, bitrate,
			 stabilization, hdr, focus_mode, exposure_mode, outcome, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, e.Fingerprint, e.CameraID, res, e.FPS, e.Codec, e.Bitrate,
		stabilization, hdr, e.FocusMode, e.ExposureMode, e.Outcome, e.DurationMS, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("store: log stream: %w", err)
	}
	return nil
}

// StreamEvent describes one recorded stream session.
type StreamEvent struct {
	Fingerprint   string
	CameraID      string
	Width         int
	Height        int
	FPS           int
	Codec         string
	Bitrate       int64
	Stabilization bool
	HDR           bool
	FocusMode     string
	ExposureMode  string
	Outcome       string // SUCCESS | FAIL | CRASH | FRAME_DROPS | THERMAL | HIGH_LATENCY
	DurationMS    int64
}

// Close closes the underlying database.
func (s *Store) Close() error {
	return s.db.Close()
}
