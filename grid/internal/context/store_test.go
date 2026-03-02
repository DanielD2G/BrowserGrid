package context

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func tempStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSaveAndLoadFingerprint(t *testing.T) {
	s := tempStore(t)
	fp := map[string]any{"navigator.userAgent": "Mozilla/5.0", "screen.width": float64(1920)}

	if err := s.SaveFingerprint("user1", fp); err != nil {
		t.Fatal(err)
	}

	loaded, err := s.LoadFingerprint("user1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded["navigator.userAgent"] != "Mozilla/5.0" {
		t.Fatalf("unexpected UA: %v", loaded["navigator.userAgent"])
	}
	if loaded["screen.width"] != float64(1920) {
		t.Fatalf("unexpected width: %v", loaded["screen.width"])
	}
}

func TestLoadFingerprintNotFound(t *testing.T) {
	s := tempStore(t)
	fp, err := s.LoadFingerprint("nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if fp != nil {
		t.Fatal("expected nil for nonexistent key")
	}
}

func TestSaveAndLoadState(t *testing.T) {
	s := tempStore(t)
	state := json.RawMessage(`{"cookies":[{"name":"sid","value":"abc"}],"origins":[]}`)

	if err := s.SaveState("user1", state); err != nil {
		t.Fatal(err)
	}

	loaded, err := s.LoadState("user1")
	if err != nil {
		t.Fatal(err)
	}
	if string(loaded) != string(state) {
		t.Fatalf("state mismatch: got %s", string(loaded))
	}
}

func TestLoadStateNotFound(t *testing.T) {
	s := tempStore(t)
	state, err := s.LoadState("nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	if state != nil {
		t.Fatal("expected nil for nonexistent key")
	}
}

func TestExistsAndDelete(t *testing.T) {
	s := tempStore(t)

	if s.Exists("user1") {
		t.Fatal("should not exist yet")
	}

	_ = s.SaveFingerprint("user1", map[string]any{"test": true})
	if !s.Exists("user1") {
		t.Fatal("should exist after save")
	}

	if err := s.Delete("user1"); err != nil {
		t.Fatal(err)
	}
	if s.Exists("user1") {
		t.Fatal("should not exist after delete")
	}
}

func TestDeleteNotFound(t *testing.T) {
	s := tempStore(t)
	err := s.Delete("nonexistent")
	if err == nil {
		t.Fatal("expected error for nonexistent key")
	}
}

func TestInfo(t *testing.T) {
	s := tempStore(t)

	info := s.Info("user1")
	if info["exists"] != false {
		t.Fatal("should not exist")
	}

	_ = s.SaveFingerprint("user1", map[string]any{"test": true})
	info = s.Info("user1")
	if info["exists"] != true {
		t.Fatal("should exist")
	}
	if info["has_fingerprint"] != true {
		t.Fatal("should have fingerprint")
	}
	if info["has_state"] != false {
		t.Fatal("should not have state yet")
	}

	_ = s.SaveState("user1", json.RawMessage(`{}`))
	info = s.Info("user1")
	if info["has_state"] != true {
		t.Fatal("should have state")
	}
}

func TestInvalidKey(t *testing.T) {
	s := tempStore(t)

	if err := s.SaveFingerprint("../escape", nil); err == nil {
		t.Fatal("should reject path traversal")
	}
	if err := s.SaveFingerprint("", nil); err == nil {
		t.Fatal("should reject empty key")
	}
	if err := s.SaveFingerprint("has spaces", nil); err == nil {
		t.Fatal("should reject spaces")
	}
}

func TestFingerprintPersistence(t *testing.T) {
	dir := t.TempDir()
	s1, _ := NewStore(dir)
	fp := map[string]any{"ua": "test"}
	_ = s1.SaveFingerprint("key1", fp)

	// Create a new store instance pointing to the same dir.
	s2, _ := NewStore(dir)
	loaded, err := s2.LoadFingerprint("key1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded["ua"] != "test" {
		t.Fatal("fingerprint should persist across store instances")
	}
}

func TestStateOverwrite(t *testing.T) {
	s := tempStore(t)

	_ = s.SaveState("user1", json.RawMessage(`{"v":1}`))
	_ = s.SaveState("user1", json.RawMessage(`{"v":2}`))

	loaded, _ := s.LoadState("user1")
	var m map[string]any
	_ = json.Unmarshal(loaded, &m)
	if m["v"] != float64(2) {
		t.Fatal("state should be overwritten")
	}
}

func TestFingerprintFileFormat(t *testing.T) {
	s := tempStore(t)
	fp := map[string]any{"key": "value"}
	_ = s.SaveFingerprint("user1", fp)

	data, _ := os.ReadFile(filepath.Join(s.baseDir, "user1", "fingerprint.json"))
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal("fingerprint should be valid JSON")
	}
	if parsed["key"] != "value" {
		t.Fatal("unexpected content")
	}
}
