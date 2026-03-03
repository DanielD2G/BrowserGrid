package cluster

import (
	"sync"
	"time"
)

// Registry is a thread-safe mapping of session IDs to their node locations.
type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*SessionLocation
}

// NewRegistry creates a new session registry.
func NewRegistry() *Registry {
	return &Registry{
		sessions: make(map[string]*SessionLocation),
	}
}

// Register adds a session->node mapping.
func (r *Registry) Register(sessionID, nodeID, nodeAddr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[sessionID] = &SessionLocation{
		SessionID: sessionID,
		NodeID:    nodeID,
		NodeAddr:  nodeAddr,
		CreatedAt: time.Now(),
	}
}

// Unregister removes a session mapping.
func (r *Registry) Unregister(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sessionID)
}

// Get returns the location for a session, or nil if not found.
func (r *Registry) Get(sessionID string) *SessionLocation {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sessions[sessionID]
}

// ListByNode returns all sessions hosted on a given node.
func (r *Registry) ListByNode(nodeID string) []*SessionLocation {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result []*SessionLocation
	for _, loc := range r.sessions {
		if loc.NodeID == nodeID {
			result = append(result, loc)
		}
	}
	return result
}

// RemoveByNode removes all sessions for a given node.
func (r *Registry) RemoveByNode(nodeID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := 0
	for id, loc := range r.sessions {
		if loc.NodeID == nodeID {
			delete(r.sessions, id)
			removed++
		}
	}
	return removed
}

// Count returns the total number of registered sessions.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.sessions)
}

// All returns a copy of all session locations.
func (r *Registry) All() []*SessionLocation {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]*SessionLocation, 0, len(r.sessions))
	for _, loc := range r.sessions {
		result = append(result, loc)
	}
	return result
}
