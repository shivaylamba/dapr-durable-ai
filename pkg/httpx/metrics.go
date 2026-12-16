package httpx

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry holds this process's application metrics. Dapr sidecar metrics are
// separate and scraped from the sidecar's own port.
var Registry = prometheus.NewRegistry()

var (
	requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "durableai_http_requests_total", Help: "HTTP requests by route and status.",
	}, []string{"method", "route", "status"})
	duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "durableai_http_request_duration_seconds", Help: "HTTP request latency by route.",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"method", "route"})
)

func init() {
	Registry.MustRegister(requests, duration,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
}

// MetricsHandler serves the registry in the Prometheus text format.
func MetricsHandler() http.Handler { return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{}) }

type routeKey struct{}

// Instrument records a request's count and latency. The route label is the
// matched mux pattern, never the raw path, so IDs in URLs cannot create
// unbounded label values. Requests that no route matched are labelled "none".
func Instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := new(string)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), routeKey{}, route)))
		label := *route
		if label == "" {
			label = "none"
		}
		requests.WithLabelValues(r.Method, label, strconv.Itoa(rec.status)).Inc()
		// Long-lived streams would swamp the latency histogram.
		if rec.Header().Get("Content-Type") != "text/event-stream" {
			duration.WithLabelValues(r.Method, label).Observe(time.Since(start).Seconds())
		}
	})
}

// Routed wraps a ServeMux so Instrument can see which pattern matched. It
// must sit directly around the mux: the mux records the pattern on the
// request it is given.
func Routed(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		if route, ok := r.Context().Value(routeKey{}).(*string); ok {
			*route = r.Pattern
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Flush keeps server-sent events working through the recorder.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
