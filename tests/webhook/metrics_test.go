package webhook_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/mailpace"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestWebhookMetricsUseBoundedDimensions(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	recorder, err := webhook.NewMetrics(provider.Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]webhook.ProviderRoute{
		"mailpace": {Provider: mailpace.New(publicKey), SuccessStatus: http.StatusNoContent},
	}
	deliveryBroker := brokerFunc(func(context.Context, webhook.EmailEvent) webhook.BrokerResult {
		return webhook.BrokerResult{Target: "2pm-web", Outcome: webhook.BrokerForwarded}
	})
	handler := webhook.NewServer(routes, deliveryBroker,
		slog.New(slog.NewTextHandler(io.Discard, nil)), recorder, config.DefaultTraceDomainPrefix)

	body := testutil.MailPaceBody(t, "email.delivered")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
	if response.Code != http.StatusNoContent {
		t.Fatalf("signed response = %d", response.Code)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(
		http.MethodPost, "/webhooks/mailpace", strings.NewReader(body)))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned response = %d", response.Code)
	}

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	events := sumMetric(t, collected, webhook.InstrumentWebhookEvents)
	if len(events) != 1 {
		t.Fatalf("webhook event points = %d", len(events))
	}
	assertAttributes(t, events[0].Attributes, map[string]string{
		"mail.esp": "mailpace", "mail.app": "2pm-web",
		"mail.message.kind": "verification", "mail.event.kind": "delivered",
	})

	delivery := sumMetric(t, collected, webhook.InstrumentDeliveryOutcomes)
	if len(delivery) != 1 {
		t.Fatalf("delivery points = %d", len(delivery))
	}
	assertAttributes(t, delivery[0].Attributes, map[string]string{
		"mail.target": "2pm-web", "mail.app": "2pm-web",
		"mail.message.kind": "verification", "mail.event.kind": "delivered",
		"mail.result": "forwarded",
	})

	rejected := sumMetric(t, collected, webhook.InstrumentWebhookRejected)
	if len(rejected) != 1 {
		t.Fatalf("rejection points = %d", len(rejected))
	}
	assertAttributes(t, rejected[0].Attributes, map[string]string{
		"mail.esp": "mailpace", "mail.reason": "invalid_signature",
	})

	for _, metric := range collected.ScopeMetrics {
		for _, instrument := range metric.Metrics {
			sum, ok := instrument.Data.(metricdata.Sum[int64])
			if !ok {
				continue
			}
			for _, point := range sum.DataPoints {
				for _, attr := range point.Attributes.ToSlice() {
					if strings.Contains(attr.Value.AsString(), testutil.CorrelationTag) ||
						strings.Contains(attr.Value.AsString(), "019b8f10-6a7b-7c8d-9e0f-123456789abc") {
						t.Fatalf("correlation ID entered metric attributes: %v", attr)
					}
				}
			}
		}
	}
}

func sumMetric(
	t *testing.T,
	collected metricdata.ResourceMetrics,
	name string,
) []metricdata.DataPoint[int64] {
	t.Helper()
	for _, scope := range collected.ScopeMetrics {
		for _, instrument := range scope.Metrics {
			if instrument.Name != name {
				continue
			}
			sum, ok := instrument.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s data = %T", name, instrument.Data)
			}
			return sum.DataPoints
		}
	}
	t.Fatalf("metric %s not collected", name)
	return nil
}

func assertAttributes(
	t *testing.T,
	attributes attribute.Set,
	expected map[string]string,
) {
	t.Helper()
	for key, expectedValue := range expected {
		value, ok := attributes.Value(attribute.Key(key))
		if !ok || value.AsString() != expectedValue {
			t.Errorf("attribute %s = %q, %v; want %q", key, value.AsString(), ok, expectedValue)
		}
	}
}
