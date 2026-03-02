package metrics

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Global metrics registry.
var (
	SessionsActive          Gauge
	SessionCreateDuration   Histogram
	FPServiceLatency        Histogram
	ErrorsTotal             CounterVec
)

func init() {
	SessionsActive = Gauge{name: "browser_grid_sessions_active", help: "Current number of active browser sessions"}
	SessionCreateDuration = NewHistogram("browser_grid_session_create_duration_seconds", "Session creation latency in seconds", defaultBuckets)
	FPServiceLatency = NewHistogram("browser_grid_fpservice_latency_seconds", "Fingerprint service request latency in seconds", defaultBuckets)
	ErrorsTotal = NewCounterVec("browser_grid_errors_total", "Total errors by type")
}

var defaultBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0}

// Gauge is a metric that can go up and down.
type Gauge struct {
	name  string
	help  string
	value int64
}

func (g *Gauge) Inc()       { atomic.AddInt64(&g.value, 1) }
func (g *Gauge) Dec()       { atomic.AddInt64(&g.value, -1) }
func (g *Gauge) Set(v int64) { atomic.StoreInt64(&g.value, v) }
func (g *Gauge) Get() int64 { return atomic.LoadInt64(&g.value) }

func (g *Gauge) WriteTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n", g.name, g.help)
	fmt.Fprintf(b, "# TYPE %s gauge\n", g.name)
	fmt.Fprintf(b, "%s %d\n", g.name, g.Get())
}

// Histogram tracks the distribution of observed values.
type Histogram struct {
	name    string
	help    string
	buckets []float64

	mu      sync.Mutex
	counts  []uint64 // per-bucket cumulative counts
	sum     float64
	count   uint64
}

func NewHistogram(name, help string, buckets []float64) Histogram {
	sorted := make([]float64, len(buckets))
	copy(sorted, buckets)
	sort.Float64s(sorted)
	return Histogram{
		name:    name,
		help:    help,
		buckets: sorted,
		counts:  make([]uint64, len(sorted)),
	}
}

func (h *Histogram) Observe(v float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, bound := range h.buckets {
		if v <= bound {
			h.counts[i]++
		}
	}
	h.sum += v
	h.count++
}

func (h *Histogram) WriteTo(b *strings.Builder) {
	h.mu.Lock()
	defer h.mu.Unlock()

	fmt.Fprintf(b, "# HELP %s %s\n", h.name, h.help)
	fmt.Fprintf(b, "# TYPE %s histogram\n", h.name)
	for i, bound := range h.buckets {
		fmt.Fprintf(b, "%s_bucket{le=\"%s\"} %d\n", h.name, formatFloat(bound), h.counts[i])
	}
	fmt.Fprintf(b, "%s_bucket{le=\"+Inf\"} %d\n", h.name, h.count)
	fmt.Fprintf(b, "%s_sum %s\n", h.name, formatFloat(h.sum))
	fmt.Fprintf(b, "%s_count %d\n", h.name, h.count)
}

// CounterVec is a set of counters indexed by a label.
type CounterVec struct {
	name string
	help string
	mu   sync.Mutex
	vals map[string]*uint64
}

func NewCounterVec(name, help string) CounterVec {
	return CounterVec{
		name: name,
		help: help,
		vals: make(map[string]*uint64),
	}
}

func (c *CounterVec) Inc(label string) {
	c.mu.Lock()
	v, ok := c.vals[label]
	if !ok {
		var zero uint64
		c.vals[label] = &zero
		v = &zero
	}
	c.mu.Unlock()
	atomic.AddUint64(v, 1)
}

func (c *CounterVec) WriteTo(b *strings.Builder) {
	c.mu.Lock()
	defer c.mu.Unlock()

	fmt.Fprintf(b, "# HELP %s %s\n", c.name, c.help)
	fmt.Fprintf(b, "# TYPE %s counter\n", c.name)

	// Sort labels for stable output.
	labels := make([]string, 0, len(c.vals))
	for l := range c.vals {
		labels = append(labels, l)
	}
	sort.Strings(labels)

	for _, l := range labels {
		fmt.Fprintf(b, "%s{type=\"%s\"} %d\n", c.name, l, atomic.LoadUint64(c.vals[l]))
	}
}

// Handler returns an http.HandlerFunc that writes all metrics in Prometheus text format.
func Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		SessionsActive.WriteTo(&b)
		b.WriteString("\n")
		SessionCreateDuration.WriteTo(&b)
		b.WriteString("\n")
		FPServiceLatency.WriteTo(&b)
		b.WriteString("\n")
		ErrorsTotal.WriteTo(&b)

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(b.String()))
	}
}

func formatFloat(f float64) string {
	if f == math.Trunc(f) {
		return fmt.Sprintf("%.1f", f)
	}
	return fmt.Sprintf("%g", f)
}
