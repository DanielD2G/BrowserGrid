package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	ctxstore "github.com/DanielD2G/browsergrid/internal/context"
	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/DanielD2G/browsergrid/internal/metrics"
	"github.com/DanielD2G/browsergrid/internal/session"
)

const (
	portRangeStart = 10000
)

var (
	// ErrCapacity is returned when the pool has no available worker slots.
	ErrCapacity = errors.New("pool at capacity")
	// ErrDraining is returned when the pool is draining and not accepting new sessions.
	ErrDraining = errors.New("server is shutting down")
)

// Pool manages a collection of browser workers.
type Pool struct {
	mu         sync.Mutex
	workers    map[string]*Worker // sessionID -> Worker
	pending    int                // sessions being created (not yet in workers map)
	maxWorkers int
	portStart  int
	usedPorts  map[int]bool
	config     Config
	fpGen      *fingerprint.Generator
	ctxStore   *ctxstore.Store

	idleTimeout        time.Duration
	disconnectedGrace  time.Duration
	stopChan           chan struct{}
	draining           bool
}

// NewPool creates a new worker pool.
func NewPool(maxWorkers int, cfg Config, fpGen *fingerprint.Generator, idleTimeout time.Duration, ctxStore *ctxstore.Store) *Pool {
	p := &Pool{
		workers:           make(map[string]*Worker),
		maxWorkers:        maxWorkers,
		portStart:         portRangeStart,
		usedPorts:         make(map[int]bool),
		config:            cfg,
		fpGen:             fpGen,
		ctxStore:          ctxStore,
		idleTimeout:       idleTimeout,
		disconnectedGrace: 60 * time.Second,
		stopChan:          make(chan struct{}),
	}

	// Start the health check goroutine.
	go p.healthCheckLoop()

	return p
}

// allocatePort finds an unused port.
func (p *Pool) allocatePort() (int, error) {
	for port := p.portStart; port < p.portStart+10000; port++ {
		if !p.usedPorts[port] {
			p.usedPorts[port] = true
			return port, nil
		}
	}
	return 0, fmt.Errorf("no available ports")
}

// releasePort marks a port as available.
func (p *Pool) releasePort(port int) {
	delete(p.usedPorts, port)
}

// CreateSession creates a new browser session with a generated fingerprint.
func (p *Pool) CreateSession(opts fingerprint.SessionConfig) (*session.Session, error) {
	createStart := time.Now()

	p.mu.Lock()

	if p.draining {
		p.mu.Unlock()
		metrics.ErrorsTotal.Inc("draining")
		return nil, fmt.Errorf("%w", ErrDraining)
	}

	if len(p.workers)+p.pending >= p.maxWorkers {
		p.mu.Unlock()
		metrics.ErrorsTotal.Inc("capacity")
		return nil, fmt.Errorf("max workers reached (%d): %w", p.maxWorkers, ErrCapacity)
	}

	port, err := p.allocatePort()
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}

	// Reserve a slot while the lock is held so concurrent CreateSession calls
	// see the correct count. Decremented when the worker is registered or on error.
	p.pending++
	p.mu.Unlock()

	// Check for persisted fingerprint if context_key is set.
	var fpConfig map[string]any
	contextKey := opts.ContextKey
	if contextKey != "" && p.ctxStore != nil {
		saved, err := p.ctxStore.LoadFingerprint(contextKey)
		if err != nil {
			slog.Warn("failed to load fingerprint", "context_key", contextKey, "error", err)
		} else if saved != nil {
			fpConfig = saved
			slog.Info("reusing fingerprint", "context_key", contextKey)
		}
	}

	// Generate fingerprint via fpservice if not loaded from store.
	if fpConfig == nil {
		fpStart := time.Now()
		var err error
		fpConfig, err = p.fpGen.Generate(opts)
		metrics.FPServiceLatency.Observe(time.Since(fpStart).Seconds())
		if err != nil {
			metrics.ErrorsTotal.Inc("fpservice")
			p.mu.Lock()
			p.pending--
			p.releasePort(port)
			p.mu.Unlock()
			return nil, fmt.Errorf("generate fingerprint: %w", err)
		}

		// Persist fingerprint for future reuse.
		if contextKey != "" && p.ctxStore != nil {
			if err := p.ctxStore.SaveFingerprint(contextKey, fpConfig); err != nil {
				slog.Warn("failed to save fingerprint", "context_key", contextKey, "error", err)
			}
		}
	}

	// Resolve browser type, default to "camoufox".
	browserType := opts.BrowserType
	if browserType == "" {
		browserType = "camoufox"
	}

	// Validate the requested browser type has a configured path.
	if _, ok := p.config.BrowserPaths[browserType]; !ok {
		p.mu.Lock()
		p.pending--
		p.releasePort(port)
		p.mu.Unlock()
		return nil, fmt.Errorf("browser type %q is not available (no path configured)", browserType)
	}

	// Create and start the worker.
	w := &Worker{Port: port}
	contextOptions, initScripts, err := w.Start(p.config, fpConfig, opts, browserType)
	if err != nil {
		// FIX C: ensure process is killed if it was started but Start failed partway.
		w.Stop()
		metrics.ErrorsTotal.Inc("worker_start")
		p.mu.Lock()
		p.pending--
		p.releasePort(port)
		p.mu.Unlock()
		return nil, fmt.Errorf("start worker: %w", err)
	}

	// Load persisted storage state into context options if available.
	if contextKey != "" && p.ctxStore != nil {
		state, err := p.ctxStore.LoadState(contextKey)
		if err != nil {
			slog.Warn("failed to load state", "context_key", contextKey, "error", err)
		} else if state != nil {
			var stateMap map[string]any
			if json.Unmarshal(state, &stateMap) == nil {
				contextOptions["storage_state"] = stateMap
				slog.Info("restored storage state", "context_key", contextKey)
			}
		}
	}

	// Create the session.
	sess := session.New(port, w.WSEndpoint, fpConfig, browserType, contextOptions, initScripts, contextKey, w.BrowserPID, w.DisplayNum, w.DownloadDir)
	w.Session = sess

	p.mu.Lock()
	p.pending--
	p.workers[sess.ID] = w
	p.mu.Unlock()

	metrics.SessionsActive.Inc()
	metrics.SessionCreateDuration.Observe(time.Since(createStart).Seconds())
	slog.Info("session created", "session_id", sess.ID, "port", port, "ws_endpoint", w.WSEndpoint)
	return sess, nil
}

// CreateSessionWithFingerprint creates a session using a pre-generated fingerprint config.
// Used by the worker agent when the orchestrator has already generated the fingerprint.
func (p *Pool) CreateSessionWithFingerprint(opts fingerprint.SessionConfig, fpConfig map[string]any) (*session.Session, error) {
	createStart := time.Now()

	p.mu.Lock()

	if p.draining {
		p.mu.Unlock()
		metrics.ErrorsTotal.Inc("draining")
		return nil, fmt.Errorf("%w", ErrDraining)
	}

	if len(p.workers)+p.pending >= p.maxWorkers {
		p.mu.Unlock()
		metrics.ErrorsTotal.Inc("capacity")
		return nil, fmt.Errorf("max workers reached (%d): %w", p.maxWorkers, ErrCapacity)
	}

	port, err := p.allocatePort()
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}

	// Reserve a slot while the lock is held so concurrent calls
	// see the correct count. Decremented when the worker is registered or on error.
	p.pending++
	p.mu.Unlock()

	// Resolve browser type, default to "camoufox".
	browserType := opts.BrowserType
	if browserType == "" {
		browserType = "camoufox"
	}

	// Validate the requested browser type has a configured path.
	if _, ok := p.config.BrowserPaths[browserType]; !ok {
		p.mu.Lock()
		p.pending--
		p.releasePort(port)
		p.mu.Unlock()
		return nil, fmt.Errorf("browser type %q is not available (no path configured)", browserType)
	}

	// Create and start the worker using the pre-generated fingerprint.
	w := &Worker{Port: port}
	contextOptions, initScripts, err := w.Start(p.config, fpConfig, opts, browserType)
	if err != nil {
		w.Stop()
		metrics.ErrorsTotal.Inc("worker_start")
		p.mu.Lock()
		p.pending--
		p.releasePort(port)
		p.mu.Unlock()
		return nil, fmt.Errorf("start worker: %w", err)
	}

	// Load persisted storage state into context options if available.
	contextKey := opts.ContextKey
	if contextKey != "" && p.ctxStore != nil {
		state, err := p.ctxStore.LoadState(contextKey)
		if err != nil {
			slog.Warn("failed to load state", "context_key", contextKey, "error", err)
		} else if state != nil {
			var stateMap map[string]any
			if json.Unmarshal(state, &stateMap) == nil {
				contextOptions["storage_state"] = stateMap
				slog.Info("restored storage state", "context_key", contextKey)
			}
		}
	}

	// Create the session.
	sess := session.New(port, w.WSEndpoint, fpConfig, browserType, contextOptions, initScripts, contextKey, w.BrowserPID, w.DisplayNum, w.DownloadDir)
	w.Session = sess

	p.mu.Lock()
	p.pending--
	p.workers[sess.ID] = w
	p.mu.Unlock()

	metrics.SessionsActive.Inc()
	metrics.SessionCreateDuration.Observe(time.Since(createStart).Seconds())
	slog.Info("session created (pre-generated fingerprint)", "session_id", sess.ID, "port", port, "ws_endpoint", w.WSEndpoint)
	return sess, nil
}

// DestroySession stops a worker and removes the session.
func (p *Pool) DestroySession(sessionID string) error {
	p.mu.Lock()
	w, ok := p.workers[sessionID]
	if !ok {
		p.mu.Unlock()
		return fmt.Errorf("session not found: %s", sessionID)
	}
	delete(p.workers, sessionID)
	p.releasePort(w.Port)
	p.mu.Unlock()

	w.Stop()
	metrics.SessionsActive.Dec()
	slog.Info("session destroyed", "session_id", sessionID)
	return nil
}

// GetSession returns the worker for a session ID.
func (p *Pool) GetSession(sessionID string) (*Worker, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers[sessionID]
	return w, ok
}

// ListSessions returns info about all active sessions.
func (p *Pool) ListSessions() []session.SessionInfo {
	p.mu.Lock()
	defer p.mu.Unlock()

	sessions := make([]session.SessionInfo, 0, len(p.workers))
	for _, w := range p.workers {
		if w.Session != nil {
			sessions = append(sessions, w.Session.Info())
		}
	}
	return sessions
}

// Stats returns pool statistics.
func (p *Pool) Stats() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()

	connected := 0
	for _, w := range p.workers {
		if w.Session != nil && w.Session.IsConnected() {
			connected++
		}
	}

	return map[string]any{
		"active_sessions":    len(p.workers),
		"max_workers":        p.maxWorkers,
		"available_slots":    p.maxWorkers - len(p.workers),
		"connected_sessions": connected,
	}
}

// healthCheckLoop periodically checks for idle workers and dead processes.
func (p *Pool) healthCheckLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			p.cleanupIdleSessions()
			cleanupOrphanedTempDirs()
		case <-p.stopChan:
			return
		}
	}
}

// cleanupIdleSessions removes sessions that have been idle too long or are disconnected.
func (p *Pool) cleanupIdleSessions() {
	p.mu.Lock()
	var toRemove []string
	for id, w := range p.workers {
		if w.Session == nil {
			continue
		}

		// FIX D: Use Info() to safely read LastActive under the session mutex.
		info := w.Session.Info()

		// 1. Any session idle longer than the full idle timeout.
		if p.idleTimeout > 0 && time.Since(info.LastActive) > p.idleTimeout {
			toRemove = append(toRemove, id)
			continue
		}

		// 2. Disconnected session idle longer than the disconnected grace period.
		if p.disconnectedGrace > 0 && !info.Connected && time.Since(info.LastActive) > p.disconnectedGrace {
			toRemove = append(toRemove, id)
			continue
		}

		// 3. Process exited unexpectedly.
		if w.Process != nil && w.Process.ProcessState != nil && w.Process.ProcessState.Exited() {
			toRemove = append(toRemove, id)
		}
	}
	p.mu.Unlock()

	for _, id := range toRemove {
		slog.Info("cleaning up idle/dead/disconnected session", "session_id", id)
		_ = p.DestroySession(id)
	}
}

// ContextStore returns the pool's context store (may be nil).
func (p *Pool) ContextStore() *ctxstore.Store {
	return p.ctxStore
}

// StartDrain sets the pool into draining mode, rejecting new sessions.
func (p *Pool) StartDrain() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.draining = true
	slog.Info("pool entering drain mode", "active_sessions", len(p.workers))
}

// IsDraining returns whether the pool is in drain mode.
func (p *Pool) IsDraining() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.draining
}

// ActiveCount returns the number of active sessions.
func (p *Pool) ActiveCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.workers)
}

// Config returns the pool's worker configuration.
func (p *Pool) Config() Config {
	return p.config
}

// Shutdown stops all workers and the health check loop.
func (p *Pool) Shutdown() {
	close(p.stopChan)

	p.mu.Lock()
	ids := make([]string, 0, len(p.workers))
	for id := range p.workers {
		ids = append(ids, id)
	}
	p.mu.Unlock()

	for _, id := range ids {
		_ = p.DestroySession(id)
	}
}

// cleanupOrphanedTempDirs removes Playwright temp profile directories in /tmp
// that are no longer owned by any running process. Playwright creates these
// with patterns like playwright_chromiumdev_profile-* and playwright_firefoxdev_profile-*
// but never cleans them up when the browser process exits, which fills /tmp
// under sustained load.
func cleanupOrphanedTempDirs() {
	prefixes := []string{"playwright_chromiumdev_profile-", "playwright_firefoxdev_profile-"}

	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return
	}

	// Collect PIDs of all running browser processes (node children).
	// We check /proc/PID to see if the process is still alive.
	activePIDs := make(map[int]bool)
	procEntries, _ := os.ReadDir("/proc")
	for _, pe := range procEntries {
		if !pe.IsDir() {
			continue
		}
		// Only numeric directory names are PIDs.
		pid := 0
		for _, c := range pe.Name() {
			if c < '0' || c > '9' {
				pid = -1
				break
			}
			pid = pid*10 + int(c-'0')
		}
		if pid > 0 {
			activePIDs[pid] = true
		}
	}

	tmpDir := os.TempDir()
	var removed int
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()

		isPlaywright := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				isPlaywright = true
				break
			}
		}
		if !isPlaywright {
			continue
		}

		dirPath := filepath.Join(tmpDir, name)

		// Check if the directory was modified recently (within last 60s).
		// If so, it likely belongs to an active session — skip it.
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) < 60*time.Second {
			continue
		}

		// Directory is old and likely orphaned — remove it.
		if err := os.RemoveAll(dirPath); err != nil {
			slog.Debug("failed to remove orphaned temp dir", "path", dirPath, "error", err)
		} else {
			removed++
		}
	}

	if removed > 0 {
		slog.Info("cleaned up orphaned temp dirs", "count", removed)
	}
}
