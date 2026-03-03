package workeragent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	ctxstore "github.com/DanielD2G/browsergrid/internal/context"
	"github.com/DanielD2G/browsergrid/internal/cluster"
	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/DanielD2G/browsergrid/internal/screencast"
	"github.com/DanielD2G/browsergrid/internal/worker"
	"github.com/google/uuid"
)

// Config holds configuration for a WorkerAgent.
type Config struct {
	InternalPort      int           // listen port for internal API (default 9091)
	OrchestratorURL   string        // required: orchestrator HTTP address
	AdvertiseAddr     string        // address this worker advertises to orchestrator
	NodeID            string        // stable node identity (auto-generated UUID if empty)
	HeartbeatInterval time.Duration // default 10s
	MaxWorkers        int
	IdleTimeout       time.Duration
	WorkerCfg         worker.Config
	FPServiceURL      string
	ContextStoreDir   string
	LiveViewEnabled   bool
}

// WorkerAgent wraps the existing worker.Pool and adds registration +
// heartbeat with the orchestrator.
type WorkerAgent struct {
	pool              *worker.Pool
	screenMgr         *screencast.Manager
	nodeID            string
	orchestratorURL   string
	advertiseAddr     string
	heartbeatInterval time.Duration
	maxWorkers        int
	httpServer        *http.Server
	stopChan          chan struct{}
	client            *http.Client
}

// New creates a new WorkerAgent from the given configuration.
func New(cfg Config) *WorkerAgent {
	if cfg.InternalPort == 0 {
		cfg.InternalPort = 9091
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 10 * time.Second
	}
	if cfg.NodeID == "" {
		cfg.NodeID = uuid.New().String()
	}

	// Create a fingerprint generator (needed by pool for non-orchestrator sessions).
	fpGen := fingerprint.NewGenerator(cfg.FPServiceURL)

	// Create context store if configured.
	var ctxStore *ctxstore.Store
	if cfg.ContextStoreDir != "" {
		var err error
		ctxStore, err = ctxstore.NewStore(cfg.ContextStoreDir)
		if err != nil {
			slog.Warn("failed to create context store", "dir", cfg.ContextStoreDir, "error", err)
		}
	}

	// Create the worker pool.
	pool := worker.NewPool(cfg.MaxWorkers, cfg.WorkerCfg, fpGen, cfg.IdleTimeout, ctxStore)

	// Create screencast manager if enabled.
	var screenMgr *screencast.Manager
	if cfg.LiveViewEnabled {
		screenMgr = screencast.NewManager()
	}

	// Set up the HTTP server and routes.
	mux := http.NewServeMux()
	a := &WorkerAgent{
		pool:              pool,
		screenMgr:         screenMgr,
		nodeID:            cfg.NodeID,
		orchestratorURL:   cfg.OrchestratorURL,
		advertiseAddr:     cfg.AdvertiseAddr,
		heartbeatInterval: cfg.HeartbeatInterval,
		maxWorkers:        cfg.MaxWorkers,
		stopChan:          make(chan struct{}),
		client: &http.Client{
			Timeout: 10 * time.Second,
		},
		httpServer: &http.Server{
			Addr:    fmt.Sprintf(":%d", cfg.InternalPort),
			Handler: mux,
		},
	}

	a.registerRoutes(mux)
	return a
}

// Start begins serving the internal HTTP API and starts the
// registration + heartbeat loop with the orchestrator.
func (a *WorkerAgent) Start() error {
	// Start the registration/heartbeat loop in the background.
	go a.registrationLoop()

	slog.Info("worker agent starting",
		"node_id", a.nodeID,
		"addr", a.httpServer.Addr,
		"orchestrator", a.orchestratorURL,
	)

	if err := a.httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return fmt.Errorf("http server: %w", err)
	}
	return nil
}

// Shutdown gracefully stops the worker agent: stops heartbeat,
// drains the pool, and shuts down the HTTP server.
func (a *WorkerAgent) Shutdown(ctx context.Context) error {
	close(a.stopChan)

	// Drain the pool (reject new sessions, wait for existing ones).
	a.pool.StartDrain()
	a.pool.Shutdown()

	// Shut down the HTTP server.
	return a.httpServer.Shutdown(ctx)
}

// Pool returns the underlying worker pool.
func (a *WorkerAgent) Pool() *worker.Pool {
	return a.pool
}

// ActiveCount returns the number of active sessions.
func (a *WorkerAgent) ActiveCount() int {
	return a.pool.ActiveCount()
}

// NodeID returns the stable node identity.
func (a *WorkerAgent) NodeID() string {
	return a.nodeID
}

// registrationLoop handles initial registration and periodic heartbeats
// with the orchestrator.
func (a *WorkerAgent) registrationLoop() {
	// Initial registration attempt (retry until success or stop).
	a.register()

	ticker := time.NewTicker(a.heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := a.heartbeat(); err != nil {
				// If orchestrator says "unknown node", re-register.
				slog.Warn("heartbeat failed, re-registering", "error", err)
				a.register()
			}
		case <-a.stopChan:
			return
		}
	}
}

// register sends a registration request to the orchestrator.
// Retries on failure with backoff until success or shutdown.
func (a *WorkerAgent) register() {
	req := cluster.RegisterRequest{
		NodeID:     a.nodeID,
		Address:    a.advertiseAddr,
		MaxWorkers: a.maxWorkers,
		Version:    "1.0.0",
	}

	body, err := json.Marshal(req)
	if err != nil {
		slog.Error("failed to marshal register request", "error", err)
		return
	}

	backoff := time.Second
	for {
		select {
		case <-a.stopChan:
			return
		default:
		}

		resp, err := a.client.Post(
			a.orchestratorURL+"/internal/register",
			"application/json",
			bytes.NewReader(body),
		)
		if err != nil {
			slog.Warn("registration failed, retrying", "error", err, "backoff", backoff)
			select {
			case <-time.After(backoff):
			case <-a.stopChan:
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()

		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
			slog.Info("registered with orchestrator",
				"node_id", a.nodeID,
				"orchestrator", a.orchestratorURL,
			)
			return
		}

		slog.Warn("registration returned non-OK status",
			"status", resp.StatusCode,
			"backoff", backoff,
		)
		select {
		case <-time.After(backoff):
		case <-a.stopChan:
			return
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// heartbeat sends a heartbeat to the orchestrator with current pool stats.
func (a *WorkerAgent) heartbeat() error {
	status := cluster.NodeStatusHealthy
	if a.pool.IsDraining() {
		status = cluster.NodeStatusDraining
	}

	req := cluster.HeartbeatRequest{
		NodeID:          a.nodeID,
		ActiveSessions:  a.pool.ActiveCount(),
		PendingSessions: 0,
		Status:          status,
	}

	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal heartbeat: %w", err)
	}

	resp, err := a.client.Post(
		a.orchestratorURL+"/internal/heartbeat",
		"application/json",
		bytes.NewReader(body),
	)
	if err != nil {
		return fmt.Errorf("heartbeat request: %w", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("heartbeat returned status %d", resp.StatusCode)
	}

	return nil
}
