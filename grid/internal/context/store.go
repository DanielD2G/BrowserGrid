package context

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// validKey matches alphanumeric, hyphens, underscores, and dots (1-128 chars).
var validKey = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

// Store persists fingerprint and storage state data per context key.
type Store struct {
	baseDir string
}

// NewStore creates a new context store rooted at baseDir.
func NewStore(baseDir string) (*Store, error) {
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return nil, fmt.Errorf("create context store dir: %w", err)
	}
	return &Store{baseDir: baseDir}, nil
}

func (s *Store) validateKey(key string) error {
	if !validKey.MatchString(key) {
		return fmt.Errorf("invalid context key %q: must match %s", key, validKey.String())
	}
	return nil
}

func (s *Store) dir(key string) string {
	return filepath.Join(s.baseDir, key)
}

// SaveFingerprint persists the fingerprint config for a context key.
func (s *Store) SaveFingerprint(key string, fp map[string]any) error {
	if err := s.validateKey(key); err != nil {
		return err
	}
	dir := s.dir(key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create context dir: %w", err)
	}
	return writeJSON(filepath.Join(dir, "fingerprint.json"), fp)
}

// LoadFingerprint returns the saved fingerprint for a key, or nil if none exists.
func (s *Store) LoadFingerprint(key string) (map[string]any, error) {
	if err := s.validateKey(key); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir(key), "fingerprint.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var fp map[string]any
	if err := json.Unmarshal(data, &fp); err != nil {
		return nil, fmt.Errorf("decode fingerprint: %w", err)
	}
	return fp, nil
}

// SaveState persists the Playwright storage state for a context key.
func (s *Store) SaveState(key string, state json.RawMessage) error {
	if err := s.validateKey(key); err != nil {
		return err
	}
	dir := s.dir(key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create context dir: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, "state.json"), state, 0o644)
}

// LoadState returns the saved storage state for a key, or nil if none exists.
func (s *Store) LoadState(key string) (json.RawMessage, error) {
	if err := s.validateKey(key); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir(key), "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return json.RawMessage(data), nil
}

// Delete removes all persisted data for a context key.
func (s *Store) Delete(key string) error {
	if err := s.validateKey(key); err != nil {
		return err
	}
	dir := s.dir(key)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return fmt.Errorf("context %q not found", key)
	}
	return os.RemoveAll(dir)
}

// Exists checks whether a context key has any persisted data.
func (s *Store) Exists(key string) bool {
	if err := s.validateKey(key); err != nil {
		return false
	}
	info, err := os.Stat(s.dir(key))
	return err == nil && info.IsDir()
}

// Info returns metadata about a persisted context.
func (s *Store) Info(key string) map[string]any {
	result := map[string]any{
		"context_key": key,
		"exists":      s.Exists(key),
	}
	if !s.Exists(key) {
		return result
	}

	_, fpErr := os.Stat(filepath.Join(s.dir(key), "fingerprint.json"))
	result["has_fingerprint"] = fpErr == nil

	_, stErr := os.Stat(filepath.Join(s.dir(key), "state.json"))
	result["has_state"] = stErr == nil

	return result
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal json: %w", err)
	}
	return os.WriteFile(path, data, 0o644)
}
