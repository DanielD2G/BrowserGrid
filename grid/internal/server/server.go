package server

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
	"github.com/DanielD2G/browsergrid/internal/fingerprint"
	"github.com/DanielD2G/browsergrid/internal/screencast"
	"github.com/DanielD2G/browsergrid/internal/worker"
	"github.com/google/uuid"
)

type contextKey string

const requestIDKey contextKey = "request_id"

// RequestIDFromContext extracts the request ID from the context.
func RequestIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey).(string); ok {
		return id
	}
	return ""
}

// requestIDMiddleware generates a UUID request ID and adds it to the context.
// It also logs request start/end with method, path, status, and duration.
func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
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

// Server is the BrowserGrid HTTP/WS server.
type Server struct {
	pool           *worker.Pool
	fpGen          *fingerprint.Generator
	screenMgr      *screencast.Manager
	apiKey         string
	allowQueryAuth bool
	httpServer     *http.Server
}

// Config holds server configuration.
type Config struct {
	Host            string
	Port            int
	MaxWorkers      int
	IdleTimeout     time.Duration
	APIKey          string
	AllowQueryAuth  bool
	WorkerCfg       worker.Config
	FPServiceURL    string
	ContextStoreDir string
	LiveViewEnabled bool
}

// New creates a new server.
func New(cfg Config) *Server {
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

	pool := worker.NewPool(cfg.MaxWorkers, cfg.WorkerCfg, fpGen, cfg.IdleTimeout, store)

	var screenMgr *screencast.Manager
	if cfg.LiveViewEnabled {
		screenMgr = screencast.NewManager()
	}

	s := &Server{
		pool:           pool,
		fpGen:          fpGen,
		screenMgr:      screenMgr,
		apiKey:         cfg.APIKey,
		allowQueryAuth: cfg.AllowQueryAuth,
	}

	mux := http.NewServeMux()
	s.registerRoutes(mux)

	s.httpServer = &http.Server{
		Addr:        fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:     s.requestIDMiddleware(mux),
		ReadTimeout: 30 * time.Second,
		// WriteTimeout is intentionally 0 (no timeout). WebSocket connections
		// are long-lived and liveness is managed by ping/pong in the proxy layer.
		// A non-zero WriteTimeout would kill WS connections after the handshake.
	}

	return s
}

// Pool returns the server's worker pool (for drain control).
func (s *Server) Pool() *worker.Pool {
	return s.pool
}

// Start starts the HTTP server.
func (s *Server) Start() error {
	slog.Info("server listening", "addr", s.httpServer.Addr)
	return s.httpServer.ListenAndServe()
}

// Shutdown gracefully shuts down the server and all workers.
func (s *Server) Shutdown(ctx context.Context) error {
	slog.Info("server shutting down")
	s.pool.Shutdown()
	return s.httpServer.Shutdown(ctx)
}

// authMiddleware checks the API key if one is configured.
func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.apiKey == "" {
			next(w, r)
			return
		}

		auth := r.Header.Get("Authorization")
		if auth == "" && s.allowQueryAuth {
			// Legacy mode: accept API key from query parameter.
			if qk := r.URL.Query().Get("api_key"); qk != "" {
				auth = "Bearer " + qk
				slog.Warn("API key passed via query parameter (deprecated)",
					"remote_addr", r.RemoteAddr,
					"request_id", RequestIDFromContext(r.Context()),
				)
			}
		}

		expected := "Bearer " + s.apiKey
		if !strings.EqualFold(auth, expected) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}

		next(w, r)
	}
}
