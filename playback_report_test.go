package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const validPlaybackReport = `{"attempt_id":"0123456789abcdef0123456789abcdef","event":"media_error","error_code":3}`

func TestPlaybackReportRoute(t *testing.T) {
	s := libraryFixture(t)
	if _, err := s.db.Exec("UPDATE videos SET media_type='video' WHERE filename IN ('clip.jpg', 'secret.jpg')"); err != nil {
		t.Fatal(err)
	}
	path := func(id int64) string { return "/api/videos/" + fmtID(id) + "/playback-report" }
	videoPath := path(libraryID(t, s, "clip.jpg"))
	lockedPath := path(libraryID(t, s, "secret.jpg"))
	imagePath := path(libraryID(t, s, "hike.jpg"))
	handler := s.routes()
	call := func(method, endpoint, origin, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://video.test"+endpoint, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("User-Agent", "test browser\n"+strings.Repeat("x", 300))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		return res
	}

	var logs bytes.Buffer
	output := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(output) })
	const origin = "http://video.test"
	for _, tc := range []struct {
		name, method, endpoint, origin, body string
		status                               int
	}{
		{"locked", "POST", lockedPath, origin, validPlaybackReport, 403},
		{"missing", "POST", path(999999), origin, validPlaybackReport, 404},
		{"image", "POST", imagePath, origin, validPlaybackReport, 400},
		{"method", "GET", videoPath, origin, "", 405},
		{"cross-origin", "POST", videoPath, "http://other.test", validPlaybackReport, 403},
		{"malformed", "POST", videoPath, origin, "{", 400},
		{"unknown field", "POST", videoPath, origin, strings.TrimSuffix(validPlaybackReport, "}") + `,"url":"secret"}`, 400},
		{"extra JSON", "POST", videoPath, origin, validPlaybackReport + "{}", 400},
		{"too large", "POST", videoPath, origin, validPlaybackReport + strings.Repeat(" ", 2048), 413},
		{"short timeout", "POST", videoPath, origin, `{"attempt_id":"0123456789abcdef0123456789abcdef","event":"seek_timeout","wait_ms":9999}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := call(tc.method, tc.endpoint, tc.origin, tc.body)
			if res.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", res.Code, tc.status, res.Body)
			}
		})
	}
	s.password = "password"
	if res := call("POST", videoPath, origin, validPlaybackReport); res.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status %d", res.Code)
	}
	s.password = ""
	if logs.Len() != 0 {
		t.Fatalf("rejected reports logged: %s", &logs)
	}
	if res := call("POST", videoPath, origin, validPlaybackReport); res.Code != 204 || res.Body.Len() != 0 {
		t.Fatalf("status %d: %s", res.Code, res.Body)
	}
	line := strings.TrimSuffix(logs.String(), "\n")
	_, payload, ok := strings.Cut(line, "playback_report ")
	var entry struct {
		playbackReport
		Timestamp time.Time `json:"timestamp"`
		VideoID   int64     `json:"video_id"`
		UserAgent string    `json:"user_agent"`
	}
	if !ok || strings.Contains(line, "\n") || json.Unmarshal([]byte(payload), &entry) != nil ||
		entry.Timestamp.IsZero() || entry.VideoID != libraryID(t, s, "clip.jpg") ||
		entry.ErrorCode == nil || *entry.ErrorCode != 3 || len(entry.UserAgent) != 256 {
		t.Fatalf("unexpected report log: %s", line)
	}
	log.SetOutput(io.Discard)
	for i := 1; i < playbackReportLimit; i++ {
		if res := call("POST", videoPath, origin, validPlaybackReport); res.Code != 204 {
			t.Fatalf("report %d status %d", i+1, res.Code)
		}
	}
	if res := call("POST", videoPath, origin, validPlaybackReport); res.Code != 429 || res.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limit status %d", res.Code)
	}
}

func TestPlaybackReportLimiterExpires(t *testing.T) {
	var limiter playbackReportLimiter
	now := time.Now()
	for i := 0; i < playbackReportLimit; i++ {
		if !limiter.allow(now) {
			t.Fatalf("rejected report %d", i+1)
		}
	}
	if limiter.allow(now.Add(time.Minute-time.Second)) || !limiter.allow(now.Add(time.Minute)) {
		t.Fatal("reports must expire after one minute")
	}
}
