package orchestrator

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/DanielD2G/browsergrid/internal/cluster"
)

// NodeManager tracks the set of registered worker nodes and their health.
type NodeManager struct {
	mu    sync.RWMutex
	nodes map[string]*cluster.NodeInfo // nodeID -> info

	heartbeatTimeout time.Duration
	purgeTimeout     time.Duration
	registry         *cluster.Registry
	stopChan         chan struct{}
}

// NewNodeManager creates a new NodeManager.
func NewNodeManager(registry *cluster.Registry, heartbeatTimeout, purgeTimeout time.Duration) *NodeManager {
	return &NodeManager{
		nodes:            make(map[string]*cluster.NodeInfo),
		heartbeatTimeout: heartbeatTimeout,
		purgeTimeout:     purgeTimeout,
		registry:         registry,
		stopChan:         make(chan struct{}),
	}
}

// Register adds or updates a worker node.
func (nm *NodeManager) Register(req cluster.RegisterRequest) *cluster.NodeInfo {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	node, exists := nm.nodes[req.NodeID]
	if exists {
		// Update existing node info.
		node.Address = req.Address
		node.MaxWorkers = req.MaxWorkers
		node.Version = req.Version
		node.Labels = req.Labels
		node.Status = cluster.NodeStatusHealthy
		node.LastHeartbeat = time.Now()
		slog.Info("node re-registered", "node_id", req.NodeID, "address", req.Address, "max_workers", req.MaxWorkers)
	} else {
		node = &cluster.NodeInfo{
			ID:            req.NodeID,
			Address:       req.Address,
			MaxWorkers:    req.MaxWorkers,
			Status:        cluster.NodeStatusHealthy,
			LastHeartbeat: time.Now(),
			Labels:        req.Labels,
			Version:       req.Version,
		}
		nm.nodes[req.NodeID] = node
		slog.Info("node registered", "node_id", req.NodeID, "address", req.Address, "max_workers", req.MaxWorkers)
	}

	return node
}

// Heartbeat updates a node's stats and timestamp. Returns an error if the
// node is not registered, signaling the worker to re-register.
func (nm *NodeManager) Heartbeat(req cluster.HeartbeatRequest) error {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	node, ok := nm.nodes[req.NodeID]
	if !ok {
		return fmt.Errorf("node %q not registered", req.NodeID)
	}

	node.ActiveSessions = req.ActiveSessions
	node.PendingSessions = req.PendingSessions
	node.Status = req.Status
	node.LastHeartbeat = time.Now()

	return nil
}

// GetNode returns a node by ID.
func (nm *NodeManager) GetNode(nodeID string) (*cluster.NodeInfo, bool) {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	node, ok := nm.nodes[nodeID]
	if !ok {
		return nil, false
	}

	// Return a copy to avoid races.
	cp := *node
	return &cp, true
}

// ListNodes returns all registered nodes.
func (nm *NodeManager) ListNodes() []*cluster.NodeInfo {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	result := make([]*cluster.NodeInfo, 0, len(nm.nodes))
	for _, n := range nm.nodes {
		cp := *n
		result = append(result, &cp)
	}
	return result
}

// HealthyNodes returns nodes whose status is healthy or degraded (not
// draining or unreachable).
func (nm *NodeManager) HealthyNodes() []*cluster.NodeInfo {
	nm.mu.RLock()
	defer nm.mu.RUnlock()

	result := make([]*cluster.NodeInfo, 0, len(nm.nodes))
	for _, n := range nm.nodes {
		if n.Status == cluster.NodeStatusHealthy || n.Status == cluster.NodeStatusDegraded {
			cp := *n
			result = append(result, &cp)
		}
	}
	return result
}

// DrainNode sets a node's status to draining.
func (nm *NodeManager) DrainNode(nodeID string) error {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	node, ok := nm.nodes[nodeID]
	if !ok {
		return fmt.Errorf("node %q not found", nodeID)
	}

	node.Status = cluster.NodeStatusDraining
	slog.Info("node set to draining", "node_id", nodeID)
	return nil
}

// RemoveNode removes a node and purges all of its sessions from the registry.
func (nm *NodeManager) RemoveNode(nodeID string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	delete(nm.nodes, nodeID)

	removed := nm.registry.RemoveByNode(nodeID)
	slog.Info("node removed", "node_id", nodeID, "sessions_purged", removed)
}

// StartHealthCheck starts a background goroutine that periodically checks
// node liveness based on heartbeat timestamps.
func (nm *NodeManager) StartHealthCheck() {
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				nm.checkHealth()
			case <-nm.stopChan:
				return
			}
		}
	}()
}

// checkHealth examines each node's last heartbeat and marks or purges
// nodes that have become unresponsive.
func (nm *NodeManager) checkHealth() {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	now := time.Now()
	var toPurge []string

	for id, node := range nm.nodes {
		sinceHeartbeat := now.Sub(node.LastHeartbeat)

		if sinceHeartbeat > nm.heartbeatTimeout && node.Status != cluster.NodeStatusUnreachable && node.Status != cluster.NodeStatusDraining {
			node.Status = cluster.NodeStatusUnreachable
			slog.Warn("node marked unreachable", "node_id", id, "since_heartbeat", sinceHeartbeat)
		}

		if node.Status == cluster.NodeStatusUnreachable && sinceHeartbeat > nm.heartbeatTimeout+nm.purgeTimeout {
			toPurge = append(toPurge, id)
		}
	}

	// Remove purge candidates outside the main loop but still under the lock.
	for _, id := range toPurge {
		delete(nm.nodes, id)
		removed := nm.registry.RemoveByNode(id)
		slog.Warn("node purged", "node_id", id, "sessions_purged", removed)
	}
}

// IncrementPending atomically increments a node's PendingSessions count.
// Call this right after selecting a node for scheduling, so subsequent
// SelectNode calls see the in-flight request.
func (nm *NodeManager) IncrementPending(nodeID string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	if node, ok := nm.nodes[nodeID]; ok {
		node.PendingSessions++
	}
}

// DecrementPending atomically decrements a node's PendingSessions count.
// Call this after the worker responds (success or failure).
func (nm *NodeManager) DecrementPending(nodeID string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	if node, ok := nm.nodes[nodeID]; ok && node.PendingSessions > 0 {
		node.PendingSessions--
	}
}

// IncrementActive atomically increments a node's ActiveSessions count.
// Call this after a session is successfully created on the worker, so the
// scheduler immediately reflects the new load without waiting for the next
// heartbeat.
func (nm *NodeManager) IncrementActive(nodeID string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	if node, ok := nm.nodes[nodeID]; ok {
		node.ActiveSessions++
	}
}

// DecrementActive atomically decrements a node's ActiveSessions count.
func (nm *NodeManager) DecrementActive(nodeID string) {
	nm.mu.Lock()
	defer nm.mu.Unlock()

	if node, ok := nm.nodes[nodeID]; ok && node.ActiveSessions > 0 {
		node.ActiveSessions--
	}
}

// Stop stops the health check goroutine.
func (nm *NodeManager) Stop() {
	close(nm.stopChan)
}
