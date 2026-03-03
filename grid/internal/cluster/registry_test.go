package cluster

import (
	"sync"
	"testing"
)

func TestRegistry_RegisterAndGet(t *testing.T) {
	r := NewRegistry()

	r.Register("sess-1", "node-a", "http://node-a:9091")
	r.Register("sess-2", "node-b", "http://node-b:9091")

	loc := r.Get("sess-1")
	if loc == nil {
		t.Fatal("expected session to be registered")
	}
	if loc.NodeID != "node-a" {
		t.Errorf("expected node-a, got %s", loc.NodeID)
	}
	if loc.NodeAddr != "http://node-a:9091" {
		t.Errorf("expected http://node-a:9091, got %s", loc.NodeAddr)
	}

	if r.Get("nonexistent") != nil {
		t.Error("expected nil for nonexistent session")
	}
}

func TestRegistry_Unregister(t *testing.T) {
	r := NewRegistry()
	r.Register("sess-1", "node-a", "http://node-a:9091")

	r.Unregister("sess-1")
	if r.Get("sess-1") != nil {
		t.Error("expected session to be unregistered")
	}
}

func TestRegistry_ListByNode(t *testing.T) {
	r := NewRegistry()
	r.Register("sess-1", "node-a", "http://node-a:9091")
	r.Register("sess-2", "node-a", "http://node-a:9091")
	r.Register("sess-3", "node-b", "http://node-b:9091")

	nodeA := r.ListByNode("node-a")
	if len(nodeA) != 2 {
		t.Errorf("expected 2 sessions for node-a, got %d", len(nodeA))
	}

	nodeB := r.ListByNode("node-b")
	if len(nodeB) != 1 {
		t.Errorf("expected 1 session for node-b, got %d", len(nodeB))
	}

	empty := r.ListByNode("node-c")
	if len(empty) != 0 {
		t.Errorf("expected 0 sessions for node-c, got %d", len(empty))
	}
}

func TestRegistry_RemoveByNode(t *testing.T) {
	r := NewRegistry()
	r.Register("sess-1", "node-a", "http://node-a:9091")
	r.Register("sess-2", "node-a", "http://node-a:9091")
	r.Register("sess-3", "node-b", "http://node-b:9091")

	removed := r.RemoveByNode("node-a")
	if removed != 2 {
		t.Errorf("expected 2 removed, got %d", removed)
	}
	if r.Count() != 1 {
		t.Errorf("expected 1 remaining, got %d", r.Count())
	}
	if r.Get("sess-3") == nil {
		t.Error("expected sess-3 to still exist")
	}
}

func TestRegistry_Count(t *testing.T) {
	r := NewRegistry()
	if r.Count() != 0 {
		t.Errorf("expected 0, got %d", r.Count())
	}

	r.Register("s1", "n1", "addr1")
	r.Register("s2", "n2", "addr2")
	if r.Count() != 2 {
		t.Errorf("expected 2, got %d", r.Count())
	}
}

func TestRegistry_All(t *testing.T) {
	r := NewRegistry()
	r.Register("s1", "n1", "a1")
	r.Register("s2", "n2", "a2")

	all := r.All()
	if len(all) != 2 {
		t.Errorf("expected 2, got %d", len(all))
	}
}

func TestRegistry_ConcurrentAccess(t *testing.T) {
	r := NewRegistry()
	var wg sync.WaitGroup

	// Concurrent writes.
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sid := "sess-" + string(rune('a'+i%26))
			r.Register(sid, "node-1", "addr")
		}(i)
	}

	// Concurrent reads.
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Count()
			r.All()
		}()
	}

	wg.Wait()
}
