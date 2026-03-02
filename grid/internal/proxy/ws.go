package proxy

import (
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	pingInterval = 15 * time.Second
	pongTimeout  = 30 * time.Second
)

// allowedOrigins is the set of allowed WebSocket origins parsed from
// the ALLOWED_ORIGINS env var at package init time. If empty, only
// same-origin requests are permitted.
var allowedOrigins map[string]bool

func init() {
	raw := os.Getenv("ALLOWED_ORIGINS")
	if raw != "" {
		allowedOrigins = make(map[string]bool)
		for _, o := range strings.Split(raw, ",") {
			o = strings.TrimSpace(o)
			if o != "" {
				allowedOrigins[o] = true
			}
		}
	}
}

var upgrader = websocket.Upgrader{
	CheckOrigin: checkOrigin,
}

// checkOrigin validates the request Origin against ALLOWED_ORIGINS.
// If ALLOWED_ORIGINS is not set, only same-origin requests are allowed.
func checkOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// No Origin header (e.g. non-browser client) — allow.
		return true
	}

	if allowedOrigins != nil {
		return allowedOrigins[origin]
	}

	// Default: same-origin check. The Origin should match the Host.
	host := r.Host
	return origin == "http://"+host || origin == "https://"+host
}

// safeConn wraps a websocket.Conn with a mutex to serialize writes.
// gorilla/websocket does not support concurrent writers.
type safeConn struct {
	*websocket.Conn
	mu sync.Mutex
}

// SafeWriteMessage writes a message while holding the write lock.
func (c *safeConn) SafeWriteMessage(msgType int, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.WriteMessage(msgType, data)
}

// SafeWriteControl writes a control frame while holding the write lock.
func (c *safeConn) SafeWriteControl(msgType int, data []byte, deadline time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.WriteControl(msgType, data, deadline)
}

// Upgrade upgrades an HTTP connection to a WebSocket connection.
func Upgrade(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	return upgrader.Upgrade(w, r, nil)
}

// ConnectToWorker dials the worker's WebSocket endpoint.
func ConnectToWorker(wsEndpoint string) (*websocket.Conn, error) {
	conn, _, err := websocket.DefaultDialer.Dial(wsEndpoint, nil)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// Bidirectional proxies messages between a client and a worker WebSocket.
// Calls onActivity on each message to track idle timeout.
// Sends ping/pong heartbeats to detect dead connections.
// Blocks until one side disconnects.
func Bidirectional(clientConn, workerConn *websocket.Conn, onActivity func()) {
	done := make(chan struct{})
	stopPing := make(chan struct{})

	client := &safeConn{Conn: clientConn}

	// Set initial read deadline and pong handler on the client connection.
	_ = clientConn.SetReadDeadline(time.Now().Add(pongTimeout))
	clientConn.SetPongHandler(func(string) error {
		_ = clientConn.SetReadDeadline(time.Now().Add(pongTimeout))
		return nil
	})

	// Ping goroutine: send pings to client every pingInterval.
	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := client.SafeWriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					slog.Debug("ping write error", "error", err)
					return
				}
			case <-stopPing:
				return
			}
		}
	}()

	// client -> worker
	go func() {
		defer close(done)
		defer workerConn.Close() // unblock main loop when client disconnects
		for {
			msgType, msg, err := clientConn.ReadMessage()
			if err != nil {
				slog.Debug("proxy client read error", "error", err)
				return
			}
			if err := workerConn.WriteMessage(msgType, msg); err != nil {
				slog.Debug("proxy worker write error", "error", err)
				return
			}
			if onActivity != nil {
				onActivity()
			}
		}
	}()

	// worker -> client (blocks)
	for {
		msgType, msg, err := workerConn.ReadMessage()
		if err != nil {
			slog.Debug("proxy worker read error", "error", err)
			break
		}
		if err := client.SafeWriteMessage(msgType, msg); err != nil {
			slog.Debug("proxy client write error", "error", err)
			break
		}
		if onActivity != nil {
			onActivity()
		}
	}

	// Send a clean close frame to the client before tearing down.
	_ = client.SafeWriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(5*time.Second),
	)

	close(stopPing)
	<-done
}
