package screencast

import (
	"fmt"
	"log/slog"
	"sync"
)

// Manager coordinates screencast sessions, ensuring only one capture runs per
// browser session. Multiple dashboard viewers share the same capture.
// All browsers use X11 root window capture on per-worker Xvfb displays.
type Manager struct {
	mu     sync.Mutex
	active map[string]*activeSession
}

type activeSession struct {
	x11   *X11Capture
	subs  map[chan []byte]bool
	subMu sync.Mutex
}

// NewManager creates a new screencast manager.
func NewManager() *Manager {
	return &Manager{
		active: make(map[string]*activeSession),
	}
}

// Subscribe starts a screencast for the session (if not already running) and
// returns a channel that receives JPEG frames.
func (m *Manager) Subscribe(sessionID string, displayNum int, fps float64) (chan []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	as, exists := m.active[sessionID]
	if !exists {
		as = &activeSession{
			subs: make(map[chan []byte]bool),
		}

		broadcast := func(data []byte) {
			as.subMu.Lock()
			defer as.subMu.Unlock()
			for ch := range as.subs {
				select {
				case ch <- data:
				default:
					// Drop frame if subscriber is slow.
				}
			}
		}

		display := fmt.Sprintf(":%d", displayNum)
		as.x11 = NewX11Capture(display, fps, broadcast)

		m.active[sessionID] = as
		slog.Info("screencast started", "session_id", sessionID, "display", display)
	}

	ch := make(chan []byte, 3)
	as.subMu.Lock()
	as.subs[ch] = true
	as.subMu.Unlock()

	return ch, nil
}

// Unsubscribe removes a subscriber. Stops the capture when no subscribers remain.
func (m *Manager) Unsubscribe(sessionID string, ch chan []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()

	as, exists := m.active[sessionID]
	if !exists {
		return
	}

	as.subMu.Lock()
	delete(as.subs, ch)
	remaining := len(as.subs)
	as.subMu.Unlock()

	if remaining == 0 {
		as.x11.Stop()
		delete(m.active, sessionID)
		slog.Info("screencast stopped (no subscribers)", "session_id", sessionID)
	}
}

// StopSession stops any active screencast for the given session.
func (m *Manager) StopSession(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	as, exists := m.active[sessionID]
	if !exists {
		return
	}

	as.x11.Stop()

	as.subMu.Lock()
	for ch := range as.subs {
		close(ch)
	}
	as.subMu.Unlock()

	delete(m.active, sessionID)
}

// SendInput dispatches an input or navigation event to the active screencast.
func (m *Manager) SendInput(sessionID string, ev InputEvent) {
	m.mu.Lock()
	as, exists := m.active[sessionID]
	m.mu.Unlock()
	if !exists {
		return
	}

	switch ev.Type {
	case "navigate":
		as.x11.Navigate(ev.URL)
	case "goBack":
		as.x11.GoBack()
	case "goForward":
		as.x11.GoForward()
	case "reload":
		as.x11.Reload()
	default:
		as.x11.DispatchInput(ev)
	}
}
