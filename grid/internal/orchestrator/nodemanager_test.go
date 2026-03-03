package orchestrator

import (
	"testing"
	"time"

	"github.com/DanielD2G/browsergrid/internal/cluster"
)

func TestNodeManager_RegisterAndGet(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	req := cluster.RegisterRequest{
		NodeID:     "node-1",
		Address:    "http://node-1:9091",
		MaxWorkers: 10,
		Version:    "1.0.0",
	}

	node := nm.Register(req)
	if node.ID != "node-1" {
		t.Errorf("expected node-1, got %s", node.ID)
	}
	if node.Status != cluster.NodeStatusHealthy {
		t.Errorf("expected healthy, got %s", node.Status)
	}

	got, ok := nm.GetNode("node-1")
	if !ok {
		t.Fatal("expected node to be found")
	}
	if got.Address != "http://node-1:9091" {
		t.Errorf("expected http://node-1:9091, got %s", got.Address)
	}
}

func TestNodeManager_Heartbeat(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	nm.Register(cluster.RegisterRequest{
		NodeID:     "node-1",
		Address:    "http://node-1:9091",
		MaxWorkers: 10,
	})

	err := nm.Heartbeat(cluster.HeartbeatRequest{
		NodeID:         "node-1",
		ActiveSessions: 5,
		Status:         cluster.NodeStatusHealthy,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	node, _ := nm.GetNode("node-1")
	if node.ActiveSessions != 5 {
		t.Errorf("expected 5 active sessions, got %d", node.ActiveSessions)
	}
}

func TestNodeManager_HeartbeatUnknownNode(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	err := nm.Heartbeat(cluster.HeartbeatRequest{
		NodeID: "unknown",
	})
	if err == nil {
		t.Error("expected error for unknown node")
	}
}

func TestNodeManager_HealthyNodes(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	nm.Register(cluster.RegisterRequest{NodeID: "a", Address: "a:9091", MaxWorkers: 10})
	nm.Register(cluster.RegisterRequest{NodeID: "b", Address: "b:9091", MaxWorkers: 10})
	nm.Register(cluster.RegisterRequest{NodeID: "c", Address: "c:9091", MaxWorkers: 10})

	if err := nm.DrainNode("c"); err != nil {
		t.Fatal(err)
	}

	healthy := nm.HealthyNodes()
	if len(healthy) != 2 {
		t.Errorf("expected 2 healthy nodes, got %d", len(healthy))
	}
}

func TestNodeManager_DrainNode(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	nm.Register(cluster.RegisterRequest{NodeID: "node-1", Address: "a:9091", MaxWorkers: 10})

	if err := nm.DrainNode("node-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	node, _ := nm.GetNode("node-1")
	if node.Status != cluster.NodeStatusDraining {
		t.Errorf("expected draining, got %s", node.Status)
	}

	if err := nm.DrainNode("nonexistent"); err == nil {
		t.Error("expected error for nonexistent node")
	}
}

func TestNodeManager_RemoveNode(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	nm.Register(cluster.RegisterRequest{NodeID: "node-1", Address: "a:9091", MaxWorkers: 10})
	reg.Register("sess-1", "node-1", "a:9091")
	reg.Register("sess-2", "node-1", "a:9091")

	nm.RemoveNode("node-1")

	_, ok := nm.GetNode("node-1")
	if ok {
		t.Error("expected node to be removed")
	}

	if reg.Count() != 0 {
		t.Errorf("expected 0 sessions in registry, got %d", reg.Count())
	}
}

func TestNodeManager_ListNodes(t *testing.T) {
	reg := cluster.NewRegistry()
	nm := NewNodeManager(reg, 30*time.Second, 60*time.Second)

	nm.Register(cluster.RegisterRequest{NodeID: "a", Address: "a:9091", MaxWorkers: 10})
	nm.Register(cluster.RegisterRequest{NodeID: "b", Address: "b:9091", MaxWorkers: 5})

	nodes := nm.ListNodes()
	if len(nodes) != 2 {
		t.Errorf("expected 2 nodes, got %d", len(nodes))
	}
}

func TestNodeManager_HealthCheck(t *testing.T) {
	reg := cluster.NewRegistry()
	// Short heartbeat timeout, longer purge timeout so we can observe
	// the unreachable state before purging happens.
	nm := NewNodeManager(reg, 50*time.Millisecond, 200*time.Millisecond)

	nm.Register(cluster.RegisterRequest{NodeID: "node-1", Address: "a:9091", MaxWorkers: 10})
	reg.Register("sess-1", "node-1", "a:9091")

	// Wait past heartbeat timeout but not purge timeout.
	time.Sleep(80 * time.Millisecond)
	nm.checkHealth()

	node, ok := nm.GetNode("node-1")
	if !ok {
		t.Fatal("node should still exist (just marked unreachable)")
	}
	if node.Status != cluster.NodeStatusUnreachable {
		t.Errorf("expected unreachable, got %s", node.Status)
	}

	// Wait past heartbeat timeout + purge timeout total.
	time.Sleep(250 * time.Millisecond)
	nm.checkHealth()

	_, ok = nm.GetNode("node-1")
	if ok {
		t.Error("expected node to be purged")
	}
	if reg.Count() != 0 {
		t.Errorf("expected 0 sessions after purge, got %d", reg.Count())
	}
}
