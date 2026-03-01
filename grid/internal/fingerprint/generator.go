package fingerprint

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Generator talks to the fpservice to generate fingerprints.
type Generator struct {
	serviceURL string
	client     *http.Client
}

// NewGenerator creates a new fingerprint generator that talks to fpservice.
func NewGenerator(serviceURL string) *Generator {
	return &Generator{
		serviceURL: serviceURL,
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// SessionConfig holds the user's session configuration request.
type SessionConfig struct {
	OS            string `json:"os,omitempty"`
	Headless      *bool  `json:"headless,omitempty"`
	ProxyServer   string `json:"proxy_server,omitempty"`
	ProxyUsername string `json:"proxy_username,omitempty"`
	ProxyPassword string `json:"proxy_password,omitempty"`
	GeoIP         *bool  `json:"geoip,omitempty"`
	Locale        string `json:"locale,omitempty"`
	BlockImages   *bool  `json:"block_images,omitempty"`
	BlockWebRTC   *bool  `json:"block_webrtc,omitempty"`
	Humanize      *bool  `json:"humanize,omitempty"`
	BrowserType   string `json:"browser_type,omitempty"`  // "camoufox" (default), "chromium", "firefox"
	ContextKey    string `json:"context_key,omitempty"`   // persistent context identifier
}

// Generate calls fpservice to produce a complete fingerprint config.
// Returns the config map ready to be serialized into CAMOU_CONFIG_* env vars.
func (g *Generator) Generate(opts SessionConfig) (map[string]any, error) {
	body, err := json.Marshal(opts)
	if err != nil {
		return nil, fmt.Errorf("marshal session config: %w", err)
	}

	resp, err := g.client.Post(
		g.serviceURL+"/generate",
		"application/json",
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, fmt.Errorf("fpservice request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// FIX H: limit error body read to 1MB to prevent unbounded memory usage.
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("fpservice returned %d: %s", resp.StatusCode, string(respBody))
	}

	var config map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&config); err != nil {
		return nil, fmt.Errorf("decode fpservice response: %w", err)
	}

	return config, nil
}

// HealthCheck verifies fpservice is reachable.
func (g *Generator) HealthCheck() error {
	resp, err := g.client.Get(g.serviceURL + "/health")
	if err != nil {
		return fmt.Errorf("fpservice health check: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fpservice unhealthy: status %d", resp.StatusCode)
	}
	return nil
}
