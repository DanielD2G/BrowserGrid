package orchestrator

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	ctxstore "github.com/DanielD2G/browsergrid/internal/context"
	"github.com/DanielD2G/browsergrid/internal/cluster"
	"github.com/DanielD2G/browsergrid/internal/discovery"
	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/google/uuid"
)

type contextKey string

const requestIDKey contextKey = "request_id"

// requestIDFromContext extracts the request ID from the context.
func requestIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey).(string); ok {
		return id
	}
	return ""
}

// Config holds the orchestrator configuration.
type Config struct {
	Host            string
	Port            int
	APIKey          string
	AllowQueryAuth  bool
	FPServiceURL    string
	ContextStoreDir string
	LiveViewEnabled bool
	DashboardHTML   []byte

	// Multi-node config
	HeartbeatTimeout  time.Duration // default 30s
	NodePurgeTimeout  time.Duration // default 60s (after unreachable)
	DiscoveryInterval time.Duration // default 15s
}

// Orchestrator is the central coordinator for a multi-node BrowserGrid cluster.
// It receives client requests, schedules sessions across worker nodes, and
// proxies WebSocket connections to the correct worker.
type Orchestrator struct {
	nodeManager     *NodeManager
	scheduler       Scheduler
	registry        *cluster.Registry
	fpGen           *fingerprint.Generator
	ctxStore        *ctxstore.Store
	discovery       discovery.ServiceDiscovery
	apiKey          string
	allowQueryAuth  bool
	httpServer      *http.Server
	liveViewEnabled bool
	dashboardHTML   []byte

	discoveryInterval time.Duration
	stopDiscovery     chan struct{}
}

// New creates a new Orchestrator.
func New(cfg Config, disc discovery.ServiceDiscovery) *Orchestrator {
	// Apply defaults.
	if cfg.HeartbeatTimeout == 0 {
		cfg.HeartbeatTimeout = 30 * time.Second
	}
	if cfg.NodePurgeTimeout == 0 {
		cfg.NodePurgeTimeout = 60 * time.Second
	}
	if cfg.DiscoveryInterval == 0 {
		cfg.DiscoveryInterval = 15 * time.Second
	}

	registry := cluster.NewRegistry()
	nodeManager := NewNodeManager(registry, cfg.HeartbeatTimeout, cfg.NodePurgeTimeout)
	fpGen := fingerprint.NewGenerator(cfg.FPServiceURL)

	var store *ctxstore.Store
	if cfg.ContextStoreDir != "" {
		var err error
		store, err = ctxstore.NewStore(cfg.ContextStoreDir)
		if err != nil {
			slog.Warn("failed to create context store", "path", cfg.ContextStoreDir, "error", err)
		} else {
			slog.Info("context store initialized", "path", cfg.ContextStoreDir)
		}
	}

	o := &Orchestrator{
		nodeManager:       nodeManager,
		scheduler:         &LeastLoadedScheduler{},
		registry:          registry,
		fpGen:             fpGen,
		ctxStore:          store,
		discovery:         disc,
		apiKey:            cfg.APIKey,
		allowQueryAuth:    cfg.AllowQueryAuth,
		liveViewEnabled:   cfg.LiveViewEnabled,
		dashboardHTML:     cfg.DashboardHTML,
		discoveryInterval: cfg.DiscoveryInterval,
		stopDiscovery:     make(chan struct{}),
	}

	mux := http.NewServeMux()
	o.registerRoutes(mux)

	o.httpServer = &http.Server{
		Addr:        fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:     o.requestIDMiddleware(mux),
		ReadTimeout: 30 * time.Second,
		// WriteTimeout is intentionally 0 (no timeout). WebSocket connections
		// are long-lived and liveness is managed by ping/pong in the proxy layer.
	}

	return o
}

// Start starts the HTTP server, discovery polling, and node health monitoring.
func (o *Orchestrator) Start() error {
	// Start node health checker.
	o.nodeManager.StartHealthCheck()
	slog.Info("node health checker started")

	// Start discovery polling if a discovery service is configured.
	if o.discovery != nil {
		go o.discoveryLoop()
		slog.Info("discovery polling started", "interval", o.discoveryInterval)
	}

	slog.Info("orchestrator listening", "addr", o.httpServer.Addr)
	return o.httpServer.ListenAndServe()
}

// Shutdown gracefully stops the orchestrator.
func (o *Orchestrator) Shutdown(ctx context.Context) error {
	slog.Info("orchestrator shutting down")

	// Stop discovery polling.
	close(o.stopDiscovery)

	// Stop health checker.
	o.nodeManager.Stop()

	// Shutdown HTTP server.
	return o.httpServer.Shutdown(ctx)
}

// discoveryLoop periodically polls the discovery service for new worker
// addresses and triggers registration for any that are not yet known.
func (o *Orchestrator) discoveryLoop() {
	ticker := time.NewTicker(o.discoveryInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			addrs, err := o.discovery.Discover()
			if err != nil {
				slog.Warn("discovery poll failed", "error", err)
				continue
			}
			o.reconcileDiscoveredNodes(addrs)
		case <-o.stopDiscovery:
			return
		}
	}
}

// reconcileDiscoveredNodes checks discovered addresses against known nodes
// and logs any new addresses found. Workers self-register, so this is
// primarily informational and could be used for proactive health probing.
func (o *Orchestrator) reconcileDiscoveredNodes(addrs []string) {
	known := o.nodeManager.ListNodes()
	knownAddrs := make(map[string]bool, len(known))
	for _, n := range known {
		knownAddrs[n.Address] = true
	}

	for _, addr := range addrs {
		if !knownAddrs[addr] {
			slog.Info("discovered new worker address (awaiting registration)", "address", addr)
		}
	}
}

// ----- Middleware -----

// requestIDMiddleware generates a UUID request ID and adds it to the context.
// It also logs request start/end with method, path, status, and duration.
func (o *Orchestrator) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := uuid.New().String()
		ctx := context.WithValue(r.Context(), requestIDKey, reqID)
		r = r.WithContext(ctx)

		sw := &statusWriter{ResponseWriter: w, status: 200}
		start := time.Now()

		slog.Info("request started",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"remote_addr", r.RemoteAddr,
		)

		next.ServeHTTP(sw, r)

		slog.Info("request completed",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

// statusWriter wraps ResponseWriter to capture the status code.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (sw *statusWriter) WriteHeader(code int) {
	sw.status = code
	sw.ResponseWriter.WriteHeader(code)
}

// Hijack implements http.Hijacker so WebSocket upgrades work through the middleware.
func (sw *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := sw.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("underlying ResponseWriter does not implement http.Hijacker")
}

// Flush implements http.Flusher for streaming responses.
func (sw *statusWriter) Flush() {
	if f, ok := sw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// authMiddleware checks the API key if one is configured.
func (o *Orchestrator) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if o.apiKey == "" {
			next(w, r)
			return
		}

		auth := r.Header.Get("Authorization")
		if auth == "" && o.allowQueryAuth {
			if qk := r.URL.Query().Get("api_key"); qk != "" {
				auth = "Bearer " + qk
				slog.Warn("API key passed via query parameter (deprecated)",
					"remote_addr", r.RemoteAddr,
					"request_id", requestIDFromContext(r.Context()),
				)
			}
		}

		expected := "Bearer " + o.apiKey
		if !strings.EqualFold(auth, expected) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}

		next(w, r)
	}
}
