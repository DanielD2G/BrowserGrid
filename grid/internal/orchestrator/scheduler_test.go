package orchestrator

import (
	"testing"

	"github.com/DanielD2G/browsergrid/internal/cluster"
)

func TestLeastLoadedScheduler_SelectsHighestCapacity(t *testing.T) {
	s := &LeastLoadedScheduler{}

	nodes := []*cluster.NodeInfo{
		{ID: "a", MaxWorkers: 10, ActiveSessions: 8, PendingSessions: 0},
		{ID: "b", MaxWorkers: 10, ActiveSessions: 3, PendingSessions: 0},
		{ID: "c", MaxWorkers: 10, ActiveSessions: 5, PendingSessions: 0},
	}

	selected, err := s.SelectNode(nodes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if selected.ID != "b" {
		t.Errorf("expected node b (7 available), got %s (%d available)", selected.ID, selected.AvailableSlots())
	}
}

func TestLeastLoadedScheduler_SkipsFullNodes(t *testing.T) {
	s := &LeastLoadedScheduler{}

	nodes := []*cluster.NodeInfo{
		{ID: "a", MaxWorkers: 10, ActiveSessions: 10},
		{ID: "b", MaxWorkers: 5, ActiveSessions: 3, PendingSessions: 2},
		{ID: "c", MaxWorkers: 10, ActiveSessions: 9},
	}

	selected, err := s.SelectNode(nodes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// b has 0 available (5-3-2=0), a has 0, c has 1
	if selected.ID != "c" {
		t.Errorf("expected node c, got %s", selected.ID)
	}
}

func TestLeastLoadedScheduler_AllFull(t *testing.T) {
	s := &LeastLoadedScheduler{}

	nodes := []*cluster.NodeInfo{
		{ID: "a", MaxWorkers: 10, ActiveSessions: 10},
		{ID: "b", MaxWorkers: 5, ActiveSessions: 5},
	}

	_, err := s.SelectNode(nodes)
	if err != ErrNoNodes {
		t.Errorf("expected ErrNoNodes, got %v", err)
	}
}

func TestLeastLoadedScheduler_EmptyList(t *testing.T) {
	s := &LeastLoadedScheduler{}

	_, err := s.SelectNode(nil)
	if err != ErrNoNodes {
		t.Errorf("expected ErrNoNodes, got %v", err)
	}

	_, err = s.SelectNode([]*cluster.NodeInfo{})
	if err != ErrNoNodes {
		t.Errorf("expected ErrNoNodes, got %v", err)
	}
}

func TestLeastLoadedScheduler_HeterogeneousNodes(t *testing.T) {
	s := &LeastLoadedScheduler{}

	nodes := []*cluster.NodeInfo{
		{ID: "small", MaxWorkers: 5, ActiveSessions: 0},   // 5 available
		{ID: "large", MaxWorkers: 50, ActiveSessions: 10},  // 40 available
	}

	selected, err := s.SelectNode(nodes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if selected.ID != "large" {
		t.Errorf("expected large (40 available), got %s (%d available)", selected.ID, selected.AvailableSlots())
	}
}
