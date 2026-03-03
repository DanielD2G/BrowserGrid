package session

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// Session represents an active browser session.
type Session struct {
	ID             string         `json:"id"`
	WSEndpoint     string         `json:"ws_endpoint"`
	Config         map[string]any `json:"config,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	LastActive     time.Time      `json:"last_active"`
	WorkerPort     int            `json:"worker_port"`
	BrowserType    string         `json:"browser_type"`
	ContextOptions map[string]any `json:"context_options,omitempty"`
	InitScripts    []string       `json:"init_scripts,omitempty"`
	Connected      bool           `json:"connected"`
	ContextKey     string         `json:"context_key,omitempty"`
	BrowserPID     int            `json:"browser_pid,omitempty"`
	DisplayNum     int            `json:"display_num,omitempty"`
	DownloadDir    string         `json:"download_dir,omitempty"`
	NodeID         string         `json:"node_id,omitempty"`

	mu sync.Mutex
}

// SessionInfo is a lightweight view of a session for API responses.
type SessionInfo struct {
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

// New creates a new session with a generated UUID.
func New(workerPort int, wsEndpoint string, config map[string]any, browserType string, contextOptions map[string]any, initScripts []string, contextKey string, browserPID int, displayNum int, downloadDir string) *Session {
	now := time.Now()
	return &Session{
		ID:             uuid.New().String(),
		WSEndpoint:     wsEndpoint,
		Config:         config,
		CreatedAt:      now,
		LastActive:     now,
		WorkerPort:     workerPort,
		BrowserType:    browserType,
		ContextOptions: contextOptions,
		InitScripts:    initScripts,
		ContextKey:     contextKey,
		BrowserPID:     browserPID,
		DisplayNum:     displayNum,
		DownloadDir:    downloadDir,
	}
}

// Touch updates the last active timestamp.
func (s *Session) Touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LastActive = time.Now()
}

// Connect marks the session as having an active WebSocket connection.
func (s *Session) Connect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Connected = true
	s.LastActive = time.Now()
}

// Disconnect marks the session as no longer having an active WebSocket connection.
func (s *Session) Disconnect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Connected = false
	s.LastActive = time.Now()
}

// IsConnected returns whether the session has an active WebSocket connection.
func (s *Session) IsConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Connected
}

// Info returns a lightweight view of the session.
func (s *Session) Info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return SessionInfo{
		ID:             s.ID,
		WSEndpoint:     s.WSEndpoint,
		CreatedAt:      s.CreatedAt,
		LastActive:     s.LastActive,
		BrowserType:    s.BrowserType,
		Connected:      s.Connected,
		ContextOptions: s.ContextOptions,
		InitScripts:    s.InitScripts,
		ContextKey:     s.ContextKey,
		BrowserPID:     s.BrowserPID,
		DisplayNum:     s.DisplayNum,
		DownloadDir:    s.DownloadDir,
		NodeID:         s.NodeID,
	}
}
