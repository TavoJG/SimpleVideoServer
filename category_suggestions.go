package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Decimal strings preserve nanoseconds and inode numbers through browser JSON.
type suggestionIdentity struct {
	Device  string `json:"device"`
	Inode   string `json:"inode"`
	Size    string `json:"size"`
	MtimeNS string `json:"mtime_ns"`
	CtimeNS string `json:"ctime_ns"`
}
type suggestionSnapshot struct {
	ID        int64              `json:"id"`
	Root      string             `json:"root"`
	Path      string             `json:"path"`
	Category  string             `json:"category"`
	SizeBytes int64              `json:"size_bytes"`
	Mtime     float64            `json:"mtime"`
	Identity  suggestionIdentity `json:"identity"`
}
type suggestionApplyRequest struct {
	Category string               `json:"category"`
	Items    []suggestionSnapshot `json:"items"`
}

func mediaSuggestionIdentity(info os.FileInfo) (suggestionIdentity, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return suggestionIdentity{}, fmt.Errorf("file identity unavailable")
	}
	return suggestionIdentity{
		Device: strconv.FormatUint(uint64(st.Dev), 10), Inode: strconv.FormatUint(st.Ino, 10),
		Size: strconv.FormatInt(info.Size(), 10), MtimeNS: strconv.FormatInt(info.ModTime().UnixNano(), 10),
		CtimeNS: strconv.FormatInt(st.Ctim.Sec*1e9+st.Ctim.Nsec, 10),
	}, nil
}

func (s *server) applyCategorySuggestions(w http.ResponseWriter, r *http.Request) {
	var req suggestionApplyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, 400, "Invalid suggestion request.")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeError(w, 400, "Expected one JSON request.")
		return
	}
	category, err := normalizeCategory(req.Category)
	if err != nil || strings.TrimSpace(req.Category) == "" {
		writeError(w, 400, "Choose a valid destination category.")
		return
	}
	if len(req.Items) < 1 || len(req.Items) > 1000 {
		writeError(w, 400, "Choose between 1 and 1000 media items.")
		return
	}
	seen := map[int64]bool{}
	for _, snapshot := range req.Items {
		if snapshot.ID <= 0 || seen[snapshot.ID] || snapshot.Root == "" || snapshot.Path == "" || snapshot.Category == "" || snapshot.Identity == (suggestionIdentity{}) {
			writeError(w, 400, "Items require unique positive IDs and source snapshots.")
			return
		}
		seen[snapshot.ID] = true
	}
	s.libraryMu.Lock()
	defer s.libraryMu.Unlock()
	if !s.canAccessCategory(r, category) {
		writeError(w, 403, "Destination category is locked.")
		return
	}
	results := make([]bulkItemResult, 0, len(req.Items))
	for _, snapshot := range req.Items {
		result := bulkItemResult{ID: snapshot.ID}
		item, err := s.queryVideo(snapshot.ID)
		if err == nil && !s.canAccessCategory(r, item.Category) {
			err = fmt.Errorf("Source category is locked.")
		}
		if err == nil {
			err = validateSuggestionSnapshot(item, snapshot)
		}
		if err == nil {
			var updated video
			updated, err = s.updateMedia(item, updateVideoRequest{Title: item.Title, Category: &category})
			if err == nil {
				result.Success = true
				result.Video = &updated
			}
		}
		if err != nil {
			result.Error = err.Error()
		}
		results = append(results, result)
	}
	writeJSON(w, 200, map[string]any{"results": results})
}

func validateSuggestionSnapshot(item video, snapshot suggestionSnapshot) error {
	stale := fmt.Errorf("Media changed or is missing; generate a fresh suggestion report.")
	if item.Missing || item.Root != snapshot.Root || item.Path != snapshot.Path || item.Category != snapshot.Category || item.SizeBytes != snapshot.SizeBytes || item.Mtime != snapshot.Mtime {
		return stale
	}
	if item.Path != filepath.Join(item.Root, item.RelativePath) {
		return stale
	}
	if err := checkFolderPath(item.Root, filepath.Dir(item.Path)); err != nil {
		return stale
	}
	info, err := os.Lstat(item.Path)
	if err != nil || !info.Mode().IsRegular() {
		return stale
	}
	identity, err := mediaSuggestionIdentity(info)
	if err != nil || identity != snapshot.Identity {
		return stale
	}
	return nil
}
