package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// httpMetrics counts and times requests by route. The route label is the
// pattern the mux matched, or "unmatched", so its values are bounded by the
// routing table whatever paths callers send.
type httpMetrics struct {
	mux      *http.ServeMux
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	rejected *prometheus.CounterVec
	cache    *prometheus.CounterVec
}

func newHTTPMetrics(mux *http.ServeMux) *httpMetrics {
	return &httpMetrics{
		mux: mux,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "flowsvc", Subsystem: "api", Name: "requests_total",
			Help: "HTTP requests answered, by route and status code.",
		}, []string{"route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "flowsvc", Subsystem: "api", Name: "request_duration_seconds",
			Help:    "Time to answer an HTTP request, by route.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route"}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "flowsvc", Subsystem: "api", Name: "rate_limited_total",
			Help: "Query requests refused for exceeding their token's request limit, by token name.",
		}, []string{"token"}),
		cache: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "flowsvc", Subsystem: "api", Name: "cache_lookups_total",
			Help: "Query answers looked up in the response cache, by result (hit or miss).",
		}, []string{"result"}),
	}
}

func (m *httpMetrics) Describe(ch chan<- *prometheus.Desc) {
	m.requests.Describe(ch)
	m.duration.Describe(ch)
	m.rejected.Describe(ch)
	m.cache.Describe(ch)
}

func (m *httpMetrics) Collect(ch chan<- prometheus.Metric) {
	m.requests.Collect(ch)
	m.duration.Collect(ch)
	m.rejected.Collect(ch)
	m.cache.Collect(ch)
}

func (m *httpMetrics) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := "unmatched"
		if _, pattern := m.mux.Handler(r); pattern != "" {
			route = pattern
		}
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(sw, r)
		m.requests.WithLabelValues(route, strconv.Itoa(sw.code)).Inc()
		m.duration.WithLabelValues(route).Observe(time.Since(start).Seconds())
	})
}

// statusWriter records the status code a handler wrote.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
