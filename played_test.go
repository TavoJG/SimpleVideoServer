package main

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPlayedValidationAndMonotonicity(t *testing.T) {
	s := libraryFixture(t)
	id := libraryID(t, s, "clip.jpg")
	path := "/api/videos/" + fmtID(id) + "/played"
	post := func(at string) int { return libraryCall(t, s, "POST", path, map[string]string{"played_at": at}).Code }
	if post(time.Now().UTC().Format(time.RFC3339Nano)) != 400 {
		t.Fatal("image accepted")
	}
	if _, err := s.db.Exec("UPDATE videos SET media_type='video' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"garbage", time.Now().Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)} {
		if post(at) != 400 {
			t.Fatal("invalid timestamp accepted")
		}
	}
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	latest := old.Add(time.Minute)
	var wg sync.WaitGroup
	for _, at := range []time.Time{latest, old, latest} {
		wg.Add(1)
		go func(at time.Time) {
			defer wg.Done()
			if status := post(at.Format(time.RFC3339Nano)); status != 200 {
				t.Errorf("playback failed: %d", status)
			}
		}(at)
	}
	wg.Wait()
	var stored int64
	if err := s.db.QueryRow("SELECT last_reproduced FROM categories WHERE name='Travel'").Scan(&stored); err != nil || stored != latest.UnixMilli() {
		t.Fatalf("stored %d: %v", stored, err)
	}
	if err := initDB(s.db); err != nil {
		t.Fatal(err)
	}
	categories, err := s.queryCategories()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range categories {
		if c.Name == "Travel" && (c.LastReproduced == nil || *c.LastReproduced != latest.Format(time.RFC3339Nano)) {
			t.Fatalf("timestamp lost: %+v", c)
		}
	}
	if post(time.Now().Add(time.Hour).Format(time.RFC3339Nano)) != 200 {
		t.Fatal("future rejected")
	}
	if err := s.db.QueryRow("SELECT last_reproduced FROM categories WHERE name='Travel'").Scan(&stored); err != nil || stored > time.Now().UnixMilli() {
		t.Fatal("future not clamped")
	}
	if _, err := s.db.Exec("UPDATE videos SET category='Private' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if post(latest.Format(time.RFC3339Nano)) != 403 {
		t.Fatal("locked accepted")
	}
	if _, err := s.db.Exec("UPDATE videos SET category='Hikes' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if post(latest.Format(time.RFC3339Nano)) != 200 {
		t.Fatal("moved report failed")
	}
	if _, err := s.db.Exec("UPDATE videos SET missing=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if post(latest.Format(time.RFC3339Nano)) != 404 {
		t.Fatal("missing accepted")
	}
	if res := libraryCall(t, s, "GET", path, nil); res.Code != 405 {
		t.Fatal("GET accepted")
	}
}
func TestPlayedFailureAndAuthentication(t *testing.T) {
	s := libraryFixture(t)
	id := libraryID(t, s, "clip.jpg")
	s.db.Exec("UPDATE videos SET media_type='video' WHERE id=?", id)
	path := "/api/videos/" + fmtID(id) + "/played"
	body := map[string]string{"played_at": time.Now().UTC().Format(time.RFC3339Nano)}
	s.password = "secret"
	if res := libraryCall(t, s, "POST", path, body); res.Code != 401 {
		t.Fatalf("auth: %d", res.Code)
	}
	s.password = ""
	if _, err := s.db.Exec(`CREATE TRIGGER reject_played BEFORE UPDATE OF last_reproduced ON categories BEGIN SELECT RAISE(ABORT,'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if res := libraryCall(t, s, "POST", path, body); res.Code != 503 {
		t.Fatalf("failure: %d", res.Code)
	}
	var value sql.NullInt64
	if err := s.db.QueryRow("SELECT last_reproduced FROM categories WHERE name='Travel'").Scan(&value); err != nil || value.Valid {
		t.Fatal("failed write committed")
	}
}
func TestPlayedLegacyMigrationAndConnections(t *testing.T) {
	db, err := sql.Open("sqlite", reliableSQLiteDSN(t.TempDir()+"/legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE categories(id INTEGER PRIMARY KEY,name TEXT UNIQUE COLLATE NOCASE,last_reproduced TEXT); INSERT INTO categories VALUES(1,'Uncategorized','2026-01-01T00:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = initDB(db); err != nil {
			t.Fatal(err)
		}
	}
	var ms int64
	if err = db.QueryRow("SELECT last_reproduced FROM categories WHERE id=1").Scan(&ms); err != nil || ms != time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("migration: %d %v", ms, err)
	}
	for i := 0; i < 2; i++ {
		conn, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var timeout, full int
		conn.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&timeout)
		conn.QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&full)
		if timeout != 5000 || full != 2 {
			t.Fatalf("pragmas %d %d", timeout, full)
		}
	}
}
func TestPlayedResponse(t *testing.T) {
	s := libraryFixture(t)
	id := libraryID(t, s, "clip.jpg")
	s.db.Exec("UPDATE videos SET media_type='video' WHERE id=?", id)
	res := httptest.NewRecorder()
	s.routes().ServeHTTP(res, httptest.NewRequest("POST", "/api/videos/"+fmtID(id)+"/played", strings.NewReader(`{"played_at":"`+time.Now().UTC().Format(time.RFC3339Nano)+`"}`)))
	var payload struct {
		Category string `json:"category"`
		Time     string `json:"last_reproduced"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || payload.Category != "Travel" || payload.Time == "" {
		t.Fatalf("response %s", res.Body.String())
	}
}

func TestPlayedSurvivesRenameScanAndDatabaseReopen(t *testing.T) {
	s, root := foldersFixture(t)
	folderFile(t, root, "Trips/clip.mp4")
	folderScan(t, s, root)
	id := libraryID(t, s, "clip.mp4")
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	if res := libraryCall(t, s, "POST", "/api/videos/"+fmtID(id)+"/played", map[string]string{"played_at": at.Format(time.RFC3339Nano)}); res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	if res := folderCall(s.managedRenameCategory, `{"from":"Trips","to":"Journeys"}`); res.Code != 200 {
		t.Fatal(res.Body.String())
	}
	folderScan(t, s, root)
	var dbPath string
	rows, err := s.db.Query("PRAGMA database_list")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int
		var name, path string
		if err = rows.Scan(&seq, &name, &path); err != nil {
			t.Fatal(err)
		}
		if name == "main" {
			dbPath = path
		}
	}
	rows.Close()
	if dbPath == "" {
		t.Fatal("missing database path")
	}
	if err = s.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sql.Open("sqlite", reliableSQLiteDSN(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err = initDB(reopened); err != nil {
		t.Fatal(err)
	}
	var ms int64
	if err = reopened.QueryRow("SELECT last_reproduced FROM categories WHERE name='Journeys'").Scan(&ms); err != nil || ms != at.UnixMilli() {
		t.Fatalf("history after reopen: %d %v", ms, err)
	}
}
