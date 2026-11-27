package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"
)

const playbackReportLimit = 60

type playbackReportLimiter struct {
	mu       sync.Mutex
	accepted [playbackReportLimit]time.Time
	next     int
}

func (l *playbackReportLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.accepted[l.next]) < time.Minute {
		return false
	}
	l.accepted[l.next] = now
	l.next = (l.next + 1) % len(l.accepted)
	return true
}

type playbackReport struct {
	AttemptID    string   `json:"attempt_id"`
	Event        string   `json:"event"`
	ErrorCode    *int     `json:"error_code"`
	WaitMS       *int64   `json:"wait_ms"`
	Position     *float64 `json:"position_seconds"`
	Duration     *float64 `json:"duration_seconds"`
	ReadyState   *int     `json:"ready_state"`
	NetworkState *int     `json:"network_state"`
}

var playbackAttemptID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (p playbackReport) valid() bool {
	if !playbackAttemptID.MatchString(p.AttemptID) ||
		(p.Position != nil && *p.Position < 0) ||
		(p.Duration != nil && *p.Duration < 0) ||
		(p.ReadyState != nil && (*p.ReadyState < 0 || *p.ReadyState > 4)) ||
		(p.NetworkState != nil && (*p.NetworkState < 0 || *p.NetworkState > 3)) {
		return false
	}
	switch p.Event {
	case "media_error":
		return (p.ErrorCode == nil || (*p.ErrorCode >= 2 && *p.ErrorCode <= 4)) &&
			(p.WaitMS == nil || *p.WaitMS >= 0)
	case "startup_timeout", "seek_timeout", "buffering_timeout":
		return p.ErrorCode == nil && p.WaitMS != nil && *p.WaitMS >= 10000
	default:
		return false
	}
}

func (s *server) recordPlaybackReport(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	origin, err := url.Parse(r.Header.Get("Origin"))
	fetchSite := r.Header.Get("Sec-Fetch-Site")
	if err != nil || origin.Host != r.Host || origin.User != nil ||
		origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" ||
		(fetchSite != "" && fetchSite != "same-origin") ||
		(r.TLS != nil && origin.Scheme != "https") {
		writeError(w, http.StatusForbidden, "Origin not allowed.")
		return
	}
	auth, err := s.ownerAuthentication()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Authentication unavailable.")
		return
	}
	if !auth.validMutation(r) {
		writeError(w, http.StatusForbidden, "Origin not allowed.")
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "Expected application/json.")
		return
	}

	var report playbackReport
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&report)
	if err == nil {
		err = decoder.Decode(&struct{}{})
		if err == io.EOF && report.valid() {
			err = nil
		} else if err == nil || err == io.EOF {
			err = errors.New("invalid playback report")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "Playback report is too large.")
			return
		}
		writeError(w, http.StatusBadRequest, "Invalid playback report.")
		return
	}

	item, err := s.queryVideo(id)
	if errors.Is(err, sql.ErrNoRows) || item.Missing {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not load video.")
		return
	}
	if !s.requireCategoryAccess(w, r, item.Category) {
		return
	}
	if item.MediaType != "video" {
		writeError(w, http.StatusBadRequest, "Select a video to report playback.")
		return
	}

	now := time.Now()
	if !s.playbackReports.allow(now) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "Too many playback reports.")
		return
	}
	userAgent := r.UserAgent()
	if len(userAgent) > 256 {
		userAgent = userAgent[:256]
	}
	entry, err := json.Marshal(struct {
		Timestamp time.Time `json:"timestamp"`
		VideoID   int64     `json:"video_id"`
		UserAgent string    `json:"user_agent"`
		playbackReport
	}{now.UTC(), id, userAgent, report})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not log playback report.")
		return
	}
	log.Printf("playback_report %s", entry)
	w.WriteHeader(http.StatusNoContent)
}
