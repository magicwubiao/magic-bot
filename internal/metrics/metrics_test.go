package metrics

import (
	"strings"
	"sync"
	"testing"
)

func TestCounterGaugeAndTextExposition(t *testing.T) {
	r := New()
	c := r.Counter("test_requests_total", "Total requests", "method", "code")
	c.Inc("GET", "200")
	c.Add(2, "GET", "200")
	c.Add(1, "POST", "500")
	c.Add(-5, "GET", "200") // ignored

	g := r.Gauge("test_active", "Active things")
	g.Set(3)
	g.Dec()
	g.Inc()
	g.Add(-1)

	h := r.Histogram("test_latency_seconds", "Latency", []float64{0.1, 1}, "op")
	h.Observe(0.05, "read")
	h.Observe(0.5, "read")
	h.Observe(5, "read")

	text := r.Text()
	for _, want := range []string{
		"# TYPE test_requests_total counter",
		`test_requests_total{method="GET",code="200"} 3`,
		`test_requests_total{method="POST",code="500"} 1`,
		"# TYPE test_active gauge",
		"test_active 2",
		"# TYPE test_latency_seconds histogram",
		`test_latency_seconds_bucket{op="read",le="0.1"} 1`,
		`test_latency_seconds_bucket{op="read",le="1"} 2`,
		`test_latency_seconds_bucket{op="read",le="+Inf"} 3`,
		`test_latency_seconds_count{op="read"} 3`,
		`test_latency_seconds_sum{op="read"} 5.55`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("exposition missing %q:\n%s", want, text)
		}
	}
	if c.Value("GET", "200") != 3 {
		t.Errorf("counter value = %v", c.Value("GET", "200"))
	}
	if g.Value() != 2 {
		t.Errorf("gauge value = %v", g.Value())
	}
}

func TestRegistryReturnsSameFamily(t *testing.T) {
	r := New()
	a := r.Counter("x_total", "help")
	b := r.Counter("x_total", "help")
	if a != b {
		t.Fatal("expected the same counter instance for a repeated name")
	}
}

func TestLabelEscaping(t *testing.T) {
	r := New()
	c := r.Counter("esc_total", "line1\nline2", "v")
	c.Inc("a\"b\\c\nd")
	text := r.Text()
	if !strings.Contains(text, `# HELP esc_total line1\nline2`) {
		t.Errorf("help not escaped:\n%s", text)
	}
	if !strings.Contains(text, `esc_total{v="a\"b\\c\nd"} 1`) {
		t.Errorf("labels not escaped:\n%s", text)
	}
}

func TestSnapshotAndConcurrency(t *testing.T) {
	r := New()
	c := r.Counter("conc_total", "c", "k")
	g := r.Gauge("conc_gauge", "g")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				c.Inc("a")
				c.Inc("b")
				g.Add(1)
				_ = r.Text()
			}
		}()
	}
	wg.Wait()
	if c.Value("a") != 800 || c.Value("b") != 800 {
		t.Errorf("counters = %v / %v", c.Value("a"), c.Value("b"))
	}
	if g.Value() != 800 {
		t.Errorf("gauge = %v", g.Value())
	}
	snap := r.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestOddLabelCountsDoNotPanic(t *testing.T) {
	r := New()
	c := r.Counter("odd_total", "h", "a", "b")
	c.Inc("only-one")
	c.Inc()
	c.Inc("1", "2", "extra-ignored")
	if got := c.Value("only-one", ""); got != 1 {
		t.Errorf("value = %v", got)
	}
	if !strings.Contains(r.Text(), `odd_total{a="only-one",b=""} 1`) {
		t.Errorf("text = %s", r.Text())
	}
}
