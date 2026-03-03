package cluster

import "time"

// NodeStatus represents the health state of a worker node.
type NodeStatus string

const (
	NodeStatusHealthy     NodeStatus = "healthy"
	NodeStatusDegraded    NodeStatus = "degraded"
	NodeStatusDraining    NodeStatus = "draining"
	NodeStatusUnreachable NodeStatus = "unreachable"
)

// NodeInfo describes a worker node's identity and capacity.
type NodeInfo struct {
	ID             string            `json:"id"`
	Address        string            `json:"address"`
	MaxWorkers     int               `json:"max_workers"`
	ActiveSessions int               `json:"active_sessions"`
	PendingSessions int              `json:"pending_sessions"`
	Status         NodeStatus        `json:"status"`
	LastHeartbeat  time.Time         `json:"last_heartbeat"`
	Labels         map[string]string `json:"labels,omitempty"`
	Version        string            `json:"version,omitempty"`
}

// AvailableSlots returns the number of sessions the node can still accept.
func (n *NodeInfo) AvailableSlots() int {
	avail := n.MaxWorkers - n.ActiveSessions - n.PendingSessions
	if avail < 0 {
		return 0
	}
	return avail
}

// SessionLocation maps a session ID to the worker node hosting it.
type SessionLocation struct {
	SessionID string    `json:"session_id"`
	NodeID    string    `json:"node_id"`
	NodeAddr  string    `json:"node_addr"`
	CreatedAt time.Time `json:"created_at"`
}

// RegisterRequest is sent by a worker to register with the orchestrator.
type RegisterRequest struct {
	NodeID     string            `json:"node_id"`
	Address    string            `json:"address"`
	MaxWorkers int               `json:"max_workers"`
	Version    string            `json:"version,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
}

// HeartbeatRequest is sent periodically by a worker to the orchestrator.
type HeartbeatRequest struct {
	NodeID          string     `json:"node_id"`
	ActiveSessions  int        `json:"active_sessions"`
	PendingSessions int        `json:"pending_sessions"`
	Status          NodeStatus `json:"status"`
}

// InternalSessionInfo is the session info returned by the worker internal API.
type InternalSessionInfo struct {
	ID             string         `json:"id"`
	WSEndpoint     string         `json:"ws_endpoint"`
	CreatedAt      time.Time      `json:"created_at"`
	LastActive     time.Time      `json:"last_active"`
	BrowserType    string         `json:"browser_type"`
	Connected      bool           `json:"connected"`
	ContextOptions map[string]any `json:"context_options,omitempty"`
	InitScripts    []string       `json:"init_scripts,omitempty"`
	ContextKey     string         `json:"context_key,omitempty"`
	BrowserPID     int            `json:"browser_pid,omitempty"`
	DisplayNum     int            `json:"display_num,omitempty"`
	DownloadDir    string         `json:"download_dir,omitempty"`
	NodeID         string         `json:"node_id,omitempty"`
}

// CreateSessionRequest is sent by the orchestrator to a worker to create a session.
type CreateSessionRequest struct {
	SessionConfig map[string]any `json:"session_config"`
	Fingerprint   map[string]any `json:"fingerprint"`
	BrowserType   string         `json:"browser_type,omitempty"`
	ContextKey    string         `json:"context_key,omitempty"`
}

// CreateSessionResponse is returned by a worker after creating a session.
type CreateSessionResponse struct {
	ID             string         `json:"id"`
	WSEndpoint     string         `json:"ws_endpoint"`
	CreatedAt      time.Time      `json:"created_at"`
	BrowserType    string         `json:"browser_type"`
	ContextKey     string         `json:"context_key,omitempty"`
	ContextOptions map[string]any `json:"context_options,omitempty"`
	InitScripts    []string       `json:"init_scripts,omitempty"`
	NodeID         string         `json:"node_id,omitempty"`
}

// WorkerStatsResponse holds worker capacity info.
type WorkerStatsResponse struct {
	ActiveSessions    int  `json:"active_sessions"`
	MaxWorkers        int  `json:"max_workers"`
	AvailableSlots    int  `json:"available_slots"`
	ConnectedSessions int  `json:"connected_sessions"`
	Draining          bool `json:"draining"`
}
