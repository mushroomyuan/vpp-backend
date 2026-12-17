package kafka

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics is the Prometheus implementation of ConsumerMetrics for the shared
// consume loop. Register Collector() on the service's /metrics endpoint. All
// instruments carry a const service label, so every consumer in the platform
// reports the same app_kafka_consumer_* family. A nil receiver is safe.
type Metrics struct {
	service    string
	messages   *prometheus.CounterVec
	errors     *prometheus.CounterVec
	poison     *prometheus.CounterVec
	lag        *prometheus.GaugeVec
	processed  *prometheus.GaugeVec
	collectors []prometheus.Collector
}

var _ ConsumerMetrics = (*Metrics)(nil)

// NewMetrics builds the consumer-loop instruments labelled with the owning
// service name.
func NewMetrics(service string) *Metrics {
	if service == "" {
		service = "unknown"
	}
	labels := prometheus.Labels{"service": service}

	m := &Metrics{
		service: service,
		messages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "app_kafka_consumer_messages_total",
			Help:        "Kafka messages fetched by a consumer loop.",
			ConstLabels: labels,
		}, []string{"source"}),
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "app_kafka_consumer_handler_errors_total",
			Help:        "Kafka fetch/commit failures and transient handler retries.",
			ConstLabels: labels,
		}, []string{"source"}),
		poison: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "app_kafka_consumer_poison_total",
			Help:        "Messages classified as poison (permanently unprocessable) and committed to unblock the partition.",
			ConstLabels: labels,
		}, []string{"source", "reason"}),
		lag: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "app_kafka_consumer_lag",
			Help:        "Last-fetch high-watermark lag from kafka-go Reader.Stats. Not consumer-group committed lag (ReadLag is unavailable with group consumers).",
			ConstLabels: labels,
		}, []string{"source"}),
		processed: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "app_kafka_consumer_last_processed_timestamp_seconds",
			Help:        "Unix time of the last message this consumer committed (processed, dropped, or skipped as poison).",
			ConstLabels: labels,
		}, []string{"source"}),
	}
	m.collectors = []prometheus.Collector{m.messages, m.errors, m.poison, m.lag, m.processed}
	return m
}

// Collector returns a single prometheus.Collector exposing all consumer-loop
// instruments.
func (m *Metrics) Collector() prometheus.Collector {
	if m == nil {
		return collectorGroup(nil)
	}
	return collectorGroup(m.collectors)
}

func (m *Metrics) IncConsumerMessages(source string) {
	if m == nil {
		return
	}
	m.messages.WithLabelValues(source).Inc()
}

func (m *Metrics) IncConsumerHandlerErrors(source string) {
	if m == nil {
		return
	}
	m.errors.WithLabelValues(source).Inc()
}

func (m *Metrics) IncConsumerPoison(source, reason string) {
	if m == nil {
		return
	}
	m.poison.WithLabelValues(source, reason).Inc()
}

func (m *Metrics) SetConsumerLag(source string, lag int64) {
	if m == nil {
		return
	}
	if lag < 0 {
		lag = 0
	}
	m.lag.WithLabelValues(source).Set(float64(lag))
}

func (m *Metrics) MarkConsumerProcessed(source string) {
	if m == nil {
		return
	}
	m.processed.WithLabelValues(source).Set(float64(time.Now().Unix()))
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
