package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DSN pragmas are applied by modernc to each newly opened connection.
func reliableSQLiteDSN(path string) string {
	if !strings.HasPrefix(path, "file:") && path != ":memory:" {
		path = (&url.URL{Scheme: "file", Path: path}).String()
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"
}

func migrateLastReproduced(db *sql.DB) error {
	if err := ensureColumn(db, "categories", "last_reproduced", "INTEGER"); err != nil {
		return err
	}
	var migrated int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_versions WHERE name='category_playback_ms_v1'").Scan(&migrated); err != nil {
		return err
	}
	if migrated != 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("SELECT id,last_reproduced FROM categories WHERE last_reproduced IS NOT NULL")
	if err != nil {
		return err
	}
	type value struct {
		id        int64
		timestamp any
	}
	var values []value
	for rows.Next() {
		var id int64
		var raw any
		if err = rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var ms any
		switch v := raw.(type) {
		case int64:
			ms = v
		case string:
			if n, e := strconv.ParseInt(v, 10, 64); e == nil {
				ms = n
			} else {
				for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05"} {
					if t, e := time.Parse(layout, v); e == nil {
						ms = t.UnixMilli()
						break
					}
				}
			}
		}
		values = append(values, value{id, ms})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if _, err = tx.Exec("ALTER TABLE categories ADD COLUMN last_reproduced_ms INTEGER"); err != nil {
		return err
	}
	for _, v := range values {
		if _, err = tx.Exec("UPDATE categories SET last_reproduced_ms=? WHERE id=?", v.timestamp, v.id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("ALTER TABLE categories DROP COLUMN last_reproduced"); err != nil {
		return err
	}
	if _, err = tx.Exec("ALTER TABLE categories RENAME COLUMN last_reproduced_ms TO last_reproduced"); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO schema_versions(name) VALUES('category_playback_ms_v1')"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *server) recordPlayed(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var req struct {
		PlayedAt string `json:"played_at"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, 400, "Invalid playback report.")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, 400, "Invalid playback report.")
		return
	}
	at, err := time.Parse(time.RFC3339Nano, req.PlayedAt)
	now := time.Now()
	if err != nil || at.Before(now.Add(-7*24*time.Hour)) {
		writeError(w, 400, "Playback time is invalid or expired.")
		return
	}
	if at.After(now) {
		at = now
	}
	s.libraryMu.Lock()
	defer s.libraryMu.Unlock()
	var category string
	var stored int64
	for attempt := 0; attempt < 3; attempt++ {
		var status int
		category, stored, status, err = s.commitPlayed(r, id, at.UnixMilli())
		if err == nil {
			if status != 200 {
				writeError(w, status, http.StatusText(status))
				return
			}
			writeJSON(w, 200, map[string]any{"category": category, "last_reproduced": time.UnixMilli(stored).UTC().Format(time.RFC3339Nano)})
			return
		}
		// Retry only lock contention; disk and other failures must remain visible.
		if !strings.Contains(strings.ToLower(err.Error()), "locked") && !strings.Contains(strings.ToLower(err.Error()), "busy") {
			break
		}
		if r.Context().Err() != nil {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 25 * time.Millisecond)
	}
	log.Printf("record playback failed for video %d: %v", id, err)
	w.Header().Set("Retry-After", "5")
	writeError(w, 503, "Could not save playback history.")
}
func (s *server) commitPlayed(r *http.Request, id, ms int64) (string, int64, int, error) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return "", 0, 0, err
	}
	defer tx.Rollback()
	var category, kind string
	var missing int
	err = tx.QueryRowContext(r.Context(), "SELECT category,media_type,missing FROM videos WHERE id=?", id).Scan(&category, &kind, &missing)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, 404, nil
	}
	if err != nil {
		return "", 0, 0, err
	}
	if !s.canAccessCategory(r, category) {
		return "", 0, 403, nil
	}
	if missing != 0 {
		return "", 0, 404, nil
	}
	if kind != "video" {
		return "", 0, 400, nil
	}
	result, err := tx.ExecContext(r.Context(), `UPDATE categories SET last_reproduced=CASE WHEN last_reproduced IS NULL OR CAST(last_reproduced AS INTEGER) < ? THEN ? ELSE last_reproduced END WHERE name=? COLLATE NOCASE`, ms, ms, category)
	if err != nil {
		return "", 0, 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", 0, 0, err
	}
	if n != 1 {
		return "", 0, 0, fmt.Errorf("category record missing")
	}
	var stored int64
	if err = tx.QueryRowContext(r.Context(), "SELECT name,last_reproduced FROM categories WHERE name=? COLLATE NOCASE", category).Scan(&category, &stored); err != nil {
		return "", 0, 0, err
	}
	err = tx.Commit()
	return category, stored, 200, err
}
