package worker

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrCapacitySentinel(t *testing.T) {
	err := ErrCapacity
	if err.Error() != "pool at capacity" {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func TestErrCapacityWrapped(t *testing.T) {
	// Simulate the wrapped error that CreateSession produces.
	wrapped := fmt.Errorf("max workers reached (%d): %w", 2, ErrCapacity)

	if !errors.Is(wrapped, ErrCapacity) {
		t.Fatal("errors.Is should match wrapped ErrCapacity")
	}

	if wrapped.Error() != "max workers reached (2): pool at capacity" {
		t.Fatalf("unexpected error message: %s", wrapped.Error())
	}
}

func TestStatsIncludesConnectedSessions(t *testing.T) {
	// We can't easily create a full pool with workers (needs fpservice),
	// but we can verify the Stats() keys exist on an empty pool.
	p := &Pool{
		workers:    make(map[string]*Worker),
		maxWorkers: 5,
		usedPorts:  make(map[int]bool),
		stopChan:   make(chan struct{}),
	}

	stats := p.Stats()

	if _, ok := stats["connected_sessions"]; !ok {
		t.Fatal("Stats() should include connected_sessions")
	}
	if stats["connected_sessions"] != 0 {
		t.Fatalf("expected 0 connected_sessions, got %v", stats["connected_sessions"])
	}
	if stats["active_sessions"] != 0 {
		t.Fatalf("expected 0 active_sessions, got %v", stats["active_sessions"])
	}
	if stats["max_workers"] != 5 {
		t.Fatalf("expected max_workers=5, got %v", stats["max_workers"])
	}
	if stats["available_slots"] != 5 {
		t.Fatalf("expected available_slots=5, got %v", stats["available_slots"])
	}
}
