package webhook_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/espdouble"
	"infra-mail-delivery-relay/internal/webhook"
)

func TestEspDoubleWebhookAcceptsUnsignedClusterTraffic(t *testing.T) {
	var forwarded webhook.EmailEvent
	routes := map[string]webhook.ProviderRoute{
		"esp-double": {Provider: espdouble.New(), SuccessStatus: http.StatusNoContent},
	}
	handler := webhook.NewServer(routes, brokerFunc(func(_ context.Context, event webhook.EmailEvent) webhook.BrokerResult {
		forwarded = event
		return webhook.BrokerResult{Target: "2pm-web", Outcome: webhook.BrokerForwarded}
	}), slog.New(slog.NewTextHandler(io.Discard, nil)), nil, config.DefaultTraceDomainPrefix)

	body := `{"event":"email.delivered","payload":{"id":42,"updated_at":"2026-01-02T03:04:05Z","message_id":"<provider-42@esp-double.test>","tags":["2pm-web:verification:abc"]}}`
	req := httptest.NewRequest(http.MethodPost, "/webhooks/esp-double", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	if response.Code != http.StatusNoContent {
		t.Fatalf("response = %d, body = %s", response.Code, response.Body.String())
	}
	if forwarded.Kind != webhook.EmailDelivered || forwarded.ProviderID != 42 {
		t.Fatalf("forwarded event = %+v", forwarded)
	}
	if forwarded.Tag == nil || forwarded.Tag.Raw != "2pm-web:verification:abc" {
		t.Fatalf("forwarded tag = %+v", forwarded.Tag)
	}
}
