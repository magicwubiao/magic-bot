// Package metrics provides a small dependency-free metrics registry that
// exposes counters, gauges and histograms in the Prometheus text format.
//
// Metrics are grouped by name; a metric name is registered once per registry
// with a fixed set of label names. Label values are passed positionally.
// All operations are safe for concurrent use.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Default is the process-wide registry used by all packages. Tests that need
// isolated metrics can create their own registry with New.
var Default = New()

// Registry owns a set of metric families.
type Registry struct {
	mu         sync.Mutex
	counters   map[string]*Counter
	gauges     map[string]*Gauge
	histograms map[string]*Histogram
}

// New creates an empty registry.
func New() *Registry {
	return &Registry{
		counters:   make(map[string]*Counter),
		gauges:     make(map[string]*Gauge),
		histograms: make(map[string]*Histogram),
	}
}

// Counter returns the counter family with the given name, creating it on first use.
func (r *Registry) Counter(name, help string, labelNames ...string) *Counter {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.counters[name]; ok {
		return c
	}
	c := &Counter{name: name, help: help, labelNames: append([]string(nil), labelNames...), samples: make(map[string]*sample)}
	r.counters[name] = c
	return c
}

// Gauge returns the gauge family with the given name, creating it on first use.
func (r *Registry) Gauge(name, help string, labelNames ...string) *Gauge {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g, ok := r.gauges[name]; ok {
		return g
	}
	g := &Gauge{name: name, help: help, labelNames: append([]string(nil), labelNames...), samples: make(map[string]*sample)}
	r.gauges[name] = g
	return g
}

// Histogram returns the histogram family with the given name. When buckets is
// empty, DefBuckets is used.
func (r *Registry) Histogram(name, help string, buckets []float64, labelNames ...string) *Histogram {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h, ok := r.histograms[name]; ok {
		return h
	}
	if len(buckets) == 0 {
		buckets = DefBuckets
	}
	cp := append([]float64(nil), buckets...)
	sort.Float64s(cp)
	h := &Histogram{name: name, help: help, labelNames: append([]string(nil), labelNames...), buckets: cp, series: make(map[string]*histSeries)}
	r.histograms[name] = h
	return h
}

// DefBuckets are the default histogram bucket upper bounds (seconds).
var DefBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// WriteTo writes all metrics in the Prometheus text exposition format.
func (r *Registry) WriteTo(w io.Writer) (int64, error) {
	var b strings.Builder
	r.mu.Lock()
	names := make([]string, 0, len(r.counters)+len(r.gauges)+len(r.histograms))
	for n := range r.counters {
		names = append(names, n)
	}
	for n := range r.gauges {
		names = append(names, n)
	}
	for n := range r.histograms {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		switch {
		case r.counters[n] != nil:
			r.counters[n].writeTo(&b)
		case r.gauges[n] != nil:
			r.gauges[n].writeTo(&b)
		case r.histograms[n] != nil:
			r.histograms[n].writeTo(&b)
		}
	}
	r.mu.Unlock()
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}

// Text returns the Prometheus text exposition of the registry.
func (r *Registry) Text() string {
	var b strings.Builder
	_, _ = r.WriteTo(&b)
	return b.String()
}

// Sample is one counter or gauge value, used for JSON snapshots.
type Sample struct {
	Name   string            `json:"name"`
	Type   string            `json:"type"`
	Labels map[string]string `json:"labels,omitempty"`
	Value  float64           `json:"value"`
}

// Snapshot returns the current counter and gauge values sorted by name.
func (r *Registry) Snapshot() []Sample {
	r.mu.Lock()
	var out []Sample
	for _, c := range r.counters {
		c.mu.Lock()
		for _, key := range sortedKeys(c.samples) {
			s := c.samples[key]
			out = append(out, Sample{Name: c.name, Type: "counter", Labels: labelsMap(c.labelNames, s.labels), Value: s.value})
		}
		c.mu.Unlock()
	}
	for _, g := range r.gauges {
		g.mu.Lock()
		for _, key := range sortedKeys(g.samples) {
			s := g.samples[key]
			out = append(out, Sample{Name: g.name, Type: "gauge", Labels: labelsMap(g.labelNames, s.labels), Value: s.value})
		}
		g.mu.Unlock()
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return labelKey(out[i].Labels) < labelKey(out[j].Labels)
	})
	return out
}

func labelsMap(names, values []string) map[string]string {
	if len(names) == 0 {
		return nil
	}
	m := make(map[string]string, len(names))
	for i, n := range names {
		v := ""
		if i < len(values) {
			v = values[i]
		}
		m[n] = v
	}
	return m
}

func labelKey(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte(';')
	}
	return b.String()
}

// sample is one labeled counter or gauge value.
type sample struct {
	labels []string
	value  float64
}

func normalizeLabels(names, values []string) (string, []string) {
	if len(names) == 0 {
		return "", nil
	}
	lv := make([]string, len(names))
	for i := range names {
		if i < len(values) {
			lv[i] = values[i]
		}
	}
	var b strings.Builder
	for _, v := range lv {
		b.WriteString(v)
		b.WriteByte(0)
	}
	return b.String(), lv
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Counter is a monotonically increasing value.
type Counter struct {
	name       string
	help       string
	labelNames []string

	mu      sync.Mutex
	samples map[string]*sample
}

// Inc adds one for the given label values.
func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Add adds v (negative values are ignored to preserve monotonicity).
func (c *Counter) Add(v float64, labelValues ...string) {
	if v < 0 || math.IsNaN(v) {
		return
	}
	key, lv := normalizeLabels(c.labelNames, labelValues)
	c.mu.Lock()
	s := c.samples[key]
	if s == nil {
		s = &sample{labels: lv}
		c.samples[key] = s
	}
	s.value += v
	c.mu.Unlock()
}

// Value returns the current value for the label values (0 when absent).
func (c *Counter) Value(labelValues ...string) float64 {
	key, _ := normalizeLabels(c.labelNames, labelValues)
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.samples[key]; s != nil {
		return s.value
	}
	return 0
}

func (c *Counter) writeTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s counter\n", c.name, escapeHelp(c.help), c.name)
	c.mu.Lock()
	for _, key := range sortedKeys(c.samples) {
		s := c.samples[key]
		b.WriteString(c.name)
		writeLabels(b, c.labelNames, s.labels)
		b.WriteByte(' ')
		b.WriteString(formatFloat(s.value))
		b.WriteByte('\n')
	}
	c.mu.Unlock()
}

// Gauge is a value that can go up and down.
type Gauge struct {
	name       string
	help       string
	labelNames []string

	mu      sync.Mutex
	samples map[string]*sample
}

// Set sets the value for the given label values.
func (g *Gauge) Set(v float64, labelValues ...string) {
	key, lv := normalizeLabels(g.labelNames, labelValues)
	g.mu.Lock()
	s := g.samples[key]
	if s == nil {
		s = &sample{labels: lv}
		g.samples[key] = s
	}
	s.value = v
	g.mu.Unlock()
}

// Add adds v (may be negative).
func (g *Gauge) Add(v float64, labelValues ...string) {
	key, lv := normalizeLabels(g.labelNames, labelValues)
	g.mu.Lock()
	s := g.samples[key]
	if s == nil {
		s = &sample{labels: lv}
		g.samples[key] = s
	}
	s.value += v
	g.mu.Unlock()
}

// Inc adds one.
func (g *Gauge) Inc(labelValues ...string) { g.Add(1, labelValues...) }

// Dec subtracts one.
func (g *Gauge) Dec(labelValues ...string) { g.Add(-1, labelValues...) }

// Value returns the current value for the label values (0 when absent).
func (g *Gauge) Value(labelValues ...string) float64 {
	key, _ := normalizeLabels(g.labelNames, labelValues)
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.samples[key]; s != nil {
		return s.value
	}
	return 0
}

func (g *Gauge) writeTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s gauge\n", g.name, escapeHelp(g.help), g.name)
	g.mu.Lock()
	for _, key := range sortedKeys(g.samples) {
		s := g.samples[key]
		b.WriteString(g.name)
		writeLabels(b, g.labelNames, s.labels)
		b.WriteByte(' ')
		b.WriteString(formatFloat(s.value))
		b.WriteByte('\n')
	}
	g.mu.Unlock()
}

// Histogram counts observations in configurable buckets.
type Histogram struct {
	name       string
	help       string
	labelNames []string
	buckets    []float64

	mu     sync.Mutex
	series map[string]*histSeries
}

type histSeries struct {
	labels []string
	counts []uint64 // per-bucket (non-cumulative), len(buckets)
	sum    float64
	count  uint64
}

// Observe records v for the given label values.
func (h *Histogram) Observe(v float64, labelValues ...string) {
	key, lv := normalizeLabels(h.labelNames, labelValues)
	h.mu.Lock()
	s := h.series[key]
	if s == nil {
		s = &histSeries{labels: lv, counts: make([]uint64, len(h.buckets))}
		h.series[key] = s
	}
	idx := sort.SearchFloat64s(h.buckets, v)
	if idx < len(h.buckets) {
		s.counts[idx]++
	}
	s.sum += v
	s.count++
	h.mu.Unlock()
}

func (h *Histogram) writeTo(b *strings.Builder) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s histogram\n", h.name, escapeHelp(h.help), h.name)
	h.mu.Lock()
	for _, key := range sortedKeys(h.series) {
		s := h.series[key]
		var cum uint64
		for i, ub := range h.buckets {
			cum += s.counts[i]
			b.WriteString(h.name)
			b.WriteString("_bucket")
			writeLabelsWith(b, h.labelNames, s.labels, "le", formatFloat(ub))
			fmt.Fprintf(b, " %d\n", cum)
		}
		b.WriteString(h.name)
		b.WriteString("_bucket")
		writeLabelsWith(b, h.labelNames, s.labels, "le", "+Inf")
		fmt.Fprintf(b, " %d\n", s.count)
		b.WriteString(h.name)
		b.WriteString("_sum")
		writeLabels(b, h.labelNames, s.labels)
		b.WriteByte(' ')
		b.WriteString(formatFloat(s.sum))
		b.WriteByte('\n')
		b.WriteString(h.name)
		b.WriteString("_count")
		writeLabels(b, h.labelNames, s.labels)
		fmt.Fprintf(b, " %d\n", s.count)
	}
	h.mu.Unlock()
}

func writeLabels(b *strings.Builder, names, values []string) {
	if len(names) == 0 {
		return
	}
	b.WriteByte('{')
	for i, n := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		v := ""
		if i < len(values) {
			v = values[i]
		}
		b.WriteString(n)
		b.WriteString(`="`)
		b.WriteString(escapeLabel(v))
		b.WriteByte('"')
	}
	b.WriteByte('}')
}

// writeLabelsWith appends one extra label to the family's label set.
func writeLabelsWith(b *strings.Builder, names, values []string, extraName, extraValue string) {
	b.WriteByte('{')
	first := true
	for i, n := range names {
		if !first {
			b.WriteByte(',')
		}
		first = false
		v := ""
		if i < len(values) {
			v = values[i]
		}
		b.WriteString(n)
		b.WriteString(`="`)
		b.WriteString(escapeLabel(v))
		b.WriteByte('"')
	}
	if !first {
		b.WriteByte(',')
	}
	b.WriteString(extraName)
	b.WriteString(`="`)
	b.WriteString(escapeLabel(extraValue))
	b.WriteString(`"}`)
}

func escapeLabel(s string) string {
	if !strings.ContainsAny(s, "\\\"\n") {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func escapeHelp(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}

func formatFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
