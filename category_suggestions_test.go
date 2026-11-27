package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func suggestionFor(t *testing.T, s *server, name string) suggestionSnapshot {
	t.Helper()
	item, err := s.queryVideo(libraryID(t, s, name))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(item.Path)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := mediaSuggestionIdentity(info)
	if err != nil {
		t.Fatal(err)
	}
	return suggestionSnapshot{ID: item.ID, Root: item.Root, Path: item.Path, Category: item.Category, SizeBytes: item.SizeBytes, Mtime: item.Mtime, Identity: identity}
}
func applySuggestionsForTest(t *testing.T, s *server, category string, items ...suggestionSnapshot) []bulkItemResult {
	t.Helper()
	res := libraryCall(t, s, "POST", "/api/category-suggestions/apply", suggestionApplyRequest{Category: category, Items: items})
	if res.Code != 200 {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	var response struct {
		Results []bulkItemResult `json:"results"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response.Results
}
func TestCategorySuggestionsMoveAndStaleRetry(t *testing.T) {
	s := libraryFixture(t)
	source := suggestionFor(t, s, "clip.jpg")
	// Changes to unrelated metadata since analysis must be preserved, not overwritten.
	if _, err := s.db.Exec("UPDATE videos SET title='Custom',favorited=1,watch_later=1 WHERE id=?", source.ID); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(source.Root, "Beaches")
	if err := os.MkdirAll(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "clip.jpg"), []byte("occupied"), 0644); err != nil {
		t.Fatal(err)
	}
	results := applySuggestionsForTest(t, s, "Beaches", source)
	if !results[0].Success {
		t.Fatal(results)
	}
	moved := results[0].Video
	if moved.Category != "Beaches" || moved.Filename != "clip_1.jpg" || moved.Title != "Custom" || !moved.Favorited || !moved.WatchLater {
		t.Fatalf("metadata lost: %+v", moved)
	}
	if _, err := os.Stat(moved.Path); err != nil {
		t.Fatal(err)
	}
	results = applySuggestionsForTest(t, s, "Other", source)
	if results[0].Success {
		t.Fatal("accepted stale source")
	}
	var count int
	s.db.QueryRow("SELECT COUNT(*) FROM categories WHERE name='Other'").Scan(&count)
	if count != 0 {
		t.Fatal("created category without successful move")
	}
}
func TestCategorySuggestionsPartialAndChangedFiles(t *testing.T) {
	s := libraryFixture(t)
	a, b := suggestionFor(t, s, "clip.jpg"), suggestionFor(t, s, "hike.jpg")
	if err := os.WriteFile(a.Path, []byte("replaced contents"), 0644); err != nil {
		t.Fatal(err)
	}
	results := applySuggestionsForTest(t, s, "Nature", a, b)
	if results[0].Success || !results[1].Success {
		t.Fatal(results)
	}
	current, _ := s.queryVideo(a.ID)
	if current.Path != a.Path {
		t.Fatal("changed file moved")
	}
	// Restoring a file to a new inode with the same byte count and mtime is still stale.
	original := suggestionFor(t, s, "secret.jpg")
	data, _ := os.ReadFile(original.Path)
	os.Remove(original.Path)
	os.WriteFile(original.Path, data, 0644)
	currentInfo, _ := os.Stat(original.Path)
	altered, _ := mediaSuggestionIdentity(currentInfo)
	if altered == original.Identity {
		t.Fatal("test file identity unexpectedly unchanged")
	}
}
func TestCategorySuggestionsAccessValidationAndMissing(t *testing.T) {
	s := libraryFixture(t)
	public := suggestionFor(t, s, "clip.jpg")
	private := suggestionFor(t, s, "secret.jpg")
	if results := applySuggestionsForTest(t, s, "Nature", private); results[0].Success {
		t.Fatal("moved locked source")
	}
	res := libraryCall(t, s, "POST", "/api/category-suggestions/apply", suggestionApplyRequest{Category: "Private", Items: []suggestionSnapshot{public}})
	if res.Code != 403 {
		t.Fatalf("locked destination %d", res.Code)
	}
	for _, req := range []suggestionApplyRequest{
		{Category: "", Items: []suggestionSnapshot{public}}, {Category: "../bad", Items: []suggestionSnapshot{public}},
		{Category: "Nature", Items: []suggestionSnapshot{public, public}}, {Category: "Nature"},
		{Category: "Nature", Items: make([]suggestionSnapshot, 1001)},
	} {
		res := libraryCall(t, s, "POST", "/api/category-suggestions/apply", req)
		if res.Code != 400 {
			t.Fatalf("invalid request accepted: %d", res.Code)
		}
	}
	if err := os.Remove(public.Path); err != nil {
		t.Fatal(err)
	}
	if results := applySuggestionsForTest(t, s, "Nature", public); results[0].Success {
		t.Fatal("moved absent file")
	}
	s.password = "required"
	request := httptest.NewRequest("POST", "/api/category-suggestions/apply", nil)
	response := httptest.NewRecorder()
	s.routes().ServeHTTP(response, request)
	if response.Code != 401 {
		t.Fatalf("unauthenticated status %d", response.Code)
	}
}
func TestCategorySuggestionsReplacementAndSymlinks(t *testing.T) {
	s := libraryFixture(t)
	source := suggestionFor(t, s, "clip.jpg")
	info, _ := os.Stat(source.Path)
	data, _ := os.ReadFile(source.Path)
	temp := filepath.Join(source.Root, "new.jpg")
	os.WriteFile(temp, data, 0644)
	os.Chtimes(temp, info.ModTime(), info.ModTime())
	os.Rename(temp, source.Path)
	if results := applySuggestionsForTest(t, s, "Nature", source); results[0].Success {
		t.Fatal("accepted replacement")
	}
	source = suggestionFor(t, s, "hike.jpg")
	os.Remove(source.Path)
	os.Symlink(filepath.Join(source.Root, "Private", "secret.jpg"), source.Path)
	if results := applySuggestionsForTest(t, s, "Nature", source); results[0].Success {
		t.Fatal("accepted symlink")
	}
}
