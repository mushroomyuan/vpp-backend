package kafka

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestMetricsCollector(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := NewMetrics("gateway")
	if err := reg.Register(m.Collector()); err != nil {
		t.Fatal(err)
	}

	m.IncConsumerMessages("resource")
	m.IncConsumerMessages("resource")
	m.IncConsumerHandlerErrors("resource")
	m.IncConsumerPoison("resource", ReasonDecode)
	m.SetConsumerLag("resource", 5)
	m.MarkConsumerProcessed("resource")

	body := scrapeRegistry(t, reg)
	for _, want := range []string{
		`app_kafka_consumer_messages_total{service="gateway",source="resource"} 2`,
		`app_kafka_consumer_handler_errors_total{service="gateway",source="resource"} 1`,
		`app_kafka_consumer_poison_total{reason="decode",service="gateway",source="resource"} 1`,
		`app_kafka_consumer_lag{service="gateway",source="resource"} 5`,
		`app_kafka_consumer_last_processed_timestamp_seconds{service="gateway",source="resource"} `,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
}

func TestMetricsNilSafe(t *testing.T) {
	t.Parallel()

	var m *Metrics
	m.IncConsumerMessages("gateway")
	m.IncConsumerHandlerErrors("gateway")
	m.IncConsumerPoison("gateway", ReasonDecode)
	m.SetConsumerLag("gateway", 1)
	m.MarkConsumerProcessed("gateway")
	if m.Collector() == nil {
		t.Fatal("nil Collector")
	}
}

func scrapeRegistry(t *testing.T, reg *prometheus.Registry) string {
	t.Helper()
	srv := httptest.NewServer(promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	defer srv.Close()
	res, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
