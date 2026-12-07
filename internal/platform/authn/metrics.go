// Package authn exposes authentication metrics shared by the JWT verifier,
// the service-token source, and the inbound service-identity middleware.
package authn

import "github.com/prometheus/client_golang/prometheus"

// Result labels for authn_jwt_verify_total.
const (
	VerifyOK               = "ok"
	VerifyMissing          = "missing"
	VerifyMalformed        = "malformed"
	VerifyInvalidSignature = "invalid_signature"
	VerifyExpired          = "expired"
	VerifyInvalidClaims    = "invalid_claims"
	VerifyKeysUnavailable  = "keys_unavailable"
)

// JWT verification kinds for authn_jwt_verify_total.
const (
	VerifyKindUser    = "user"
	VerifyKindService = "service"
	VerifyKindUnknown = "unknown"
)

// Result labels for authn_svc_token_fetch_total.
const (
	TokenFetchOK    = "ok"
	TokenFetchFail  = "fail"
	TokenFetchStale = "stale"
)

// Result labels for authn_key_verify_total.
const (
	KeyVerifyOK      = "ok"
	KeyVerifyMissing = "missing"
	KeyVerifyInvalid = "invalid"
)

// Metrics holds Prometheus instruments for authentication: JWT verification,
// service-token fetching, and east-west caller denials. It mirrors the authz
// package's Metrics shape so services register it the same way.
type Metrics struct {
	service string

	jwtVerify     *prometheus.CounterVec
	svcTokenFetch *prometheus.CounterVec
	svcDenied     *prometheus.CounterVec
	keyVerify     *prometheus.CounterVec
	collectors    []prometheus.Collector
}

// NewMetrics builds authn instruments labeled with the owning service name.
func NewMetrics(service string) *Metrics {
	if service == "" {
		service = "unknown"
	}
	constLabels := prometheus.Labels{"service": service}

	m := &Metrics{
		service: service,
		jwtVerify: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "authn_jwt_verify_total",
			Help:        "JWT verification outcomes partitioned by token kind and result.",
			ConstLabels: constLabels,
		}, []string{"kind", "result"}),
		svcTokenFetch: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "authn_svc_token_fetch_total",
			Help:        "Service-token fetch outcomes partitioned by result.",
			ConstLabels: constLabels,
		}, []string{"result"}),
		svcDenied: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "authn_svc_identity_denied_total",
			Help:        "East-west calls denied because the caller is not allowlisted.",
			ConstLabels: constLabels,
		}, []string{"caller", "method"}),
		keyVerify: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "authn_key_verify_total",
			Help:        "API-key verification outcomes partitioned by result.",
			ConstLabels: constLabels,
		}, []string{"result"}),
	}
	m.collectors = []prometheus.Collector{m.jwtVerify, m.svcTokenFetch, m.svcDenied, m.keyVerify}
	return m
}

// Collector returns a single prometheus.Collector exposing all authn metrics.
func (m *Metrics) Collector() prometheus.Collector {
	if m == nil {
		return nil
	}
	return collectorGroup(m.collectors)
}

// ObserveJWTVerify increments authn_jwt_verify_total for the token kind and
// outcome.
func (m *Metrics) ObserveJWTVerify(kind, result string) {
	if m == nil {
		return
	}
	if kind == "" {
		kind = VerifyKindUnknown
	}
	m.jwtVerify.WithLabelValues(kind, result).Inc()
}

// ObserveTokenFetch increments authn_svc_token_fetch_total for the outcome.
func (m *Metrics) ObserveTokenFetch(result string) {
	if m == nil {
		return
	}
	m.svcTokenFetch.WithLabelValues(result).Inc()
}

// ObserveIdentityDenied increments authn_svc_identity_denied_total for a caller
// rejected by the inbound allowlist.
func (m *Metrics) ObserveIdentityDenied(caller, method string) {
	if m == nil {
		return
	}
	m.svcDenied.WithLabelValues(caller, method).Inc()
}

// ObserveKeyVerify increments authn_key_verify_total for the outcome.
func (m *Metrics) ObserveKeyVerify(result string) {
	if m == nil {
		return
	}
	m.keyVerify.WithLabelValues(result).Inc()
}

type collectorGroup []prometheus.Collector

func (g collectorGroup) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range g {
		c.Describe(ch)
	}
}

func (g collectorGroup) Collect(ch chan<- prometheus.Metric) {
	for _, c := range g {
		c.Collect(ch)
	}
}
