package webhook_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"infra-mail-delivery-relay/internal/broker"
	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/logging"
	"infra-mail-delivery-relay/internal/maileroo"
	"infra-mail-delivery-relay/internal/mailpace"
	"infra-mail-delivery-relay/internal/telemetry"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type brokerFunc func(context.Context, webhook.EmailEvent) webhook.BrokerResult

func (f brokerFunc) Forward(ctx context.Context, event webhook.EmailEvent) webhook.BrokerResult {
	return f(ctx, event)
}

func newTestServer(t *testing.T) (http.Handler, ed25519.PrivateKey, *bytes.Buffer) {
	t.Helper()
	return newTestServerWithBroker(t, brokerFunc(func(context.Context, webhook.EmailEvent) webhook.BrokerResult {
		return webhook.BrokerResult{Outcome: webhook.BrokerForwarded}
	}))
}

func newTestServerWithBroker(t *testing.T, broker webhook.Broker) (http.Handler, ed25519.PrivateKey, *bytes.Buffer) {
	t.Helper()
	return newTestServerWithBrokerAndPrefix(t, broker, config.DefaultTraceDomainPrefix)
}

func newTestServerWithBrokerAndPrefix(
	t *testing.T,
	broker webhook.Broker,
	traceDomainPrefix string,
) (http.Handler, ed25519.PrivateKey, *bytes.Buffer) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	logger := logging.New(&output, slog.LevelDebug, false, nil)
	routes := map[string]webhook.ProviderRoute{
		"mailpace": {Provider: mailpace.New(publicKey), SuccessStatus: http.StatusNoContent},
	}
	return webhook.NewServer(routes, broker, logger, nil, traceDomainPrefix), privateKey, &output
}

func TestWebhookAcceptsSupportedEvents(t *testing.T) {
	handler, privateKey, output := newTestServer(t)
	for _, test := range []struct {
		providerEvent string
		kind          string
	}{
		{providerEvent: "email.queued", kind: "queued"},
		{providerEvent: "email.delivered", kind: "delivered"},
		{providerEvent: "email.deferred", kind: "deferred"},
		{providerEvent: "email.bounced", kind: "bounced"},
		{providerEvent: "email.spam", kind: "spam"},
	} {
		t.Run(test.providerEvent, func(t *testing.T) {
			output.Reset()
			body := testutil.MailPaceBody(t, test.providerEvent)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
			if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
				t.Fatalf("response = %d %q", response.Code, response.Body.String())
			}
			logs := output.String()
			for _, want := range []string{
				"INFO: mail webhook received",
				`event.name: "mail.webhook.received"`,
				`esp: "mailpace"`,
				`kind: "` + test.kind + `"`,
				`messageId: "<provider-42@mailer.mailpace.com>"`,
				`tag: "` + testutil.CorrelationTag + `"`,
				`app: "2pm-web"`,
				`messageKind: "verification"`,
			} {
				if !strings.Contains(logs, want) {
					t.Fatalf("logs missing %q:\n%s", want, logs)
				}
			}
			for _, private := range []string{
				"recipient@example.com", "sender@example.com", "private subject",
				"private html", "private text",
			} {
				if strings.Contains(logs, private) {
					t.Fatalf("logs leaked payload data %q:\n%s", private, logs)
				}
			}
		})
	}
}

func TestWebhookExtractsSanitizedE2EBaggage(t *testing.T) {
	// telemetry.Setup installs the composite propagator in production.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}))
	var seen atomic.Value
	handler, privateKey, _ := newTestServerWithBroker(t, brokerFunc(
		func(ctx context.Context, _ webhook.EmailEvent) webhook.BrokerResult {
			seen.Store(baggage.FromContext(ctx))
			return webhook.BrokerResult{Outcome: webhook.BrokerForwarded}
		}))
	request := testutil.SignedWebhookRequest(t, privateKey, testutil.MailPaceBody(t, "email.delivered"))
	request.Header.Set("baggage",
		"e2e.suite=2pm-web-mail-flow,e2e.run_id=01234567-89ab-cdef-0123-456789abcdef,recipient=a@b.io")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("response = %d", response.Code)
	}
	sanitized, ok := seen.Load().(baggage.Baggage)
	if !ok {
		t.Fatal("broker context baggage was never captured")
	}
	if sanitized.Len() != 2 {
		t.Fatalf("members = %d, want 2", sanitized.Len())
	}
	for _, member := range sanitized.Members() {
		switch member.Key() {
		case "e2e.suite":
			if member.Value() != "2pm-web-mail-flow" {
				t.Fatalf("suite = %q", member.Value())
			}
		case "e2e.run_id":
			if member.Value() != "01234567-89ab-cdef-0123-456789abcdef" {
				t.Fatalf("run id = %q", member.Value())
			}
		default:
			t.Fatalf("unexpected member %q", member.Key())
		}
	}
}

func TestWebhookBrokerOutcomeContract(t *testing.T) {
	for _, test := range []struct {
		name    string
		outcome webhook.BrokerOutcome
		status  int
		event   string
	}{
		{name: "forwarded", outcome: webhook.BrokerForwarded, status: http.StatusNoContent, event: "mail.delivery.forwarded"},
		{name: "ignored", outcome: webhook.BrokerIgnored, status: http.StatusNoContent, event: "mail.delivery.ignored"},
		{name: "rejected", outcome: webhook.BrokerRejected, status: http.StatusNoContent, event: "mail.delivery.rejected"},
		{name: "failed", outcome: webhook.BrokerFailed, status: http.StatusServiceUnavailable, event: "mail.delivery.failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, privateKey, output := newTestServerWithBroker(t, brokerFunc(func(context.Context, webhook.EmailEvent) webhook.BrokerResult {
				return webhook.BrokerResult{
					Target: "2pm-web", Outcome: test.outcome,
					Reason: "unknown_tag", Cause: "http_status", Attempts: 1, Status: 404,
				}
			}))
			body := testutil.MailPaceBody(t, "email.delivered")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
			if response.Code != test.status {
				t.Fatalf("response = %d, want %d", response.Code, test.status)
			}
			logs := output.String()
			for _, want := range []string{
				`event.name: "` + test.event + `"`,
				`target: "2pm-web"`, `kind: "delivered"`,
				`app: "2pm-web"`, `messageKind: "verification"`,
				`tag: "` + testutil.CorrelationTag + `"`, "attempts: 1", "status: 404",
			} {
				if !strings.Contains(logs, want) {
					t.Fatalf("logs missing %q:\n%s", want, logs)
				}
			}
		})
	}
}

func TestSignedWebhookForwardsThroughRealBroker(t *testing.T) {
	var forwarded map[string]string
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("missing target bearer token")
		}
		if err := json.NewDecoder(r.Body).Decode(&forwarded); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer downstream.Close()
	deliveryBroker := broker.New(broker.Deps{Target: config.Target{
		Origin: "2pm-web", URL: downstream.URL + "/api/email-events", Token: "test-token",
	}})
	handler, privateKey, _ := newTestServerWithBroker(t, deliveryBroker)
	body := testutil.MailPaceBody(t, "email.delivered")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
	if response.Code != http.StatusNoContent {
		t.Fatalf("response = %d %q", response.Code, response.Body.String())
	}
	if forwarded["tag"] != testutil.CorrelationTag || forwarded["event"] != "sent" ||
		forwarded["at"] != "2026-10-26T03:21:02.123456789Z" {
		t.Fatalf("unexpected downstream body: %+v", forwarded)
	}
}

func TestMailerooWebhook(t *testing.T) {
	var received webhook.EmailEvent
	deliveryBroker := brokerFunc(func(_ context.Context, event webhook.EmailEvent) webhook.BrokerResult {
		received = event
		return webhook.BrokerResult{Outcome: webhook.BrokerForwarded}
	})
	var output bytes.Buffer
	logger := logging.New(&output, slog.LevelDebug, false, nil)
	routes := map[string]webhook.ProviderRoute{
		"maileroo": {Provider: maileroo.New("test-secret"), SuccessStatus: http.StatusOK},
	}
	handler := webhook.NewServer(
		routes, deliveryBroker, logger, nil, config.DefaultTraceDomainPrefix,
	)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, testutil.SignedMailerooWebhookRequest(
		t, "test-secret", testutil.MailerooBody(t, "delivered"),
	))
	if response.Code != http.StatusOK || response.Body.Len() != 0 {
		t.Fatalf("response = %d %q", response.Code, response.Body.String())
	}
	if received.Kind != webhook.EmailDelivered || received.Tag == nil ||
		received.Tag.Raw != testutil.CorrelationTag {
		t.Fatalf("unexpected forwarded event: %+v", received)
	}
	logs := output.String()
	for _, want := range []string{
		`esp: "maileroo"`, `kind: "delivered"`,
		`messageId: "<provider-42@maileroo.com>"`,
		`tag: "` + testutil.CorrelationTag + `"`,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs missing %q:\n%s", want, logs)
		}
	}
	for _, private := range []string{
		"recipient@example.com", "sender@example.com", "private subject",
		"private provider response", "unrelated tag",
	} {
		if strings.Contains(logs, private) {
			t.Fatalf("logs leaked payload data %q:\n%s", private, logs)
		}
	}
}

func TestWebhookRedeliveryIsSafe(t *testing.T) {
	handler, privateKey, output := newTestServer(t)
	body := testutil.MailPaceBody(t, "email.delivered")
	for range 2 {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
		if response.Code != http.StatusNoContent {
			t.Fatalf("redelivery response = %d", response.Code)
		}
	}
	if count := strings.Count(output.String(), "INFO: mail webhook received"); count != 2 {
		t.Fatalf("received log count = %d, want 2", count)
	}
}

func TestWebhookIgnoresUnsupportedSignedEvents(t *testing.T) {
	handler, privateKey, output := newTestServer(t)
	for _, eventName := range []string{"email.opened", "email.unknown"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, testutil.MailPaceBody(t, eventName)))
		if response.Code != http.StatusNoContent {
			t.Fatalf("%s response = %d", eventName, response.Code)
		}
	}
	logs := output.String()
	if strings.Contains(logs, "mail webhook received") ||
		strings.Count(logs, "mail webhook ignored") != 2 {
		t.Fatalf("unexpected logs:\n%s", logs)
	}
	if !strings.Contains(logs, `providerEvent: "email.opened"`) {
		t.Fatalf("ignored event missing provider event:\n%s", logs)
	}
}

func TestWebhookRejectsBeforeNormalization(t *testing.T) {
	handler, privateKey, output := newTestServer(t)
	body := testutil.MailPaceBody(t, "email.queued")
	req := testutil.SignedWebhookRequest(t, privateKey, body)
	req.Header.Set("X-MailPace-Signature", base64.StdEncoding.EncodeToString([]byte("bad")))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("response = %d, want 401", response.Code)
	}
	logs := output.String()
	if !strings.Contains(logs, `reason: "invalid_signature"`) ||
		strings.Contains(logs, "mail webhook received") {
		t.Fatalf("unexpected logs:\n%s", logs)
	}
}

func TestWebhookRejectsSignedMalformedPayload(t *testing.T) {
	handler, privateKey, output := newTestServer(t)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, `{`))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("response = %d, want 400", response.Code)
	}
	if !strings.Contains(output.String(), `reason: "invalid_payload"`) {
		t.Fatalf("missing rejection log:\n%s", output.String())
	}
}

func TestWebhookBoundsBodySize(t *testing.T) {
	handler, privateKey, _ := newTestServer(t)
	body := strings.Repeat(" ", 2*1024*1024+1)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("response = %d, want 400", response.Code)
	}
}

func TestWebhookRootSpanUsesHTTPRoute(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	oldProvider := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer func() {
		otel.SetTracerProvider(oldProvider)
		_ = provider.Shutdown(context.Background())
	}()
	handler, privateKey, _ := newTestServer(t)
	body := testutil.MailPaceBody(t, "email.queued")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, body))
	if response.Code != http.StatusNoContent {
		t.Fatalf("response = %d", response.Code)
	}
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Name != "POST /webhooks/mailpace" ||
		spans[0].SpanKind != trace.SpanKindServer {
		t.Fatalf("unexpected spans: %+v", spans)
	}
	attributes := make(map[attribute.Key]attribute.Value)
	for _, item := range spans[0].Attributes {
		attributes[item.Key] = item.Value
	}
	if attributes["http.request.method"].AsString() != http.MethodPost ||
		attributes["http.route"].AsString() != "/webhooks/mailpace" ||
		attributes["http.response.status_code"].AsInt64() != http.StatusNoContent {
		t.Fatalf("unexpected HTTP attributes: %+v", attributes)
	}
	tag := webhook.SelectCorrelationTag([]string{testutil.CorrelationTag})
	if tag == nil {
		t.Fatal("test correlation tag is invalid")
	}
	wantBucket := telemetry.TraceSampleBucket(config.DefaultTraceDomainPrefix, tag.ID)
	if attributes["telemetry.class"].AsString() != "mail" ||
		attributes["telemetry.sample.bucket"].AsInt64() != int64(wantBucket) {
		t.Fatalf("unexpected sampling attributes: %+v", attributes)
	}
}

func TestWebhookRootSpanSamplingFallbackAndCustomPrefix(t *testing.T) {
	for _, test := range []struct {
		name         string
		tags         []string
		domainPrefix string
		useTag       bool
	}{
		{name: "missing tag", domainPrefix: config.DefaultTraceDomainPrefix},
		{
			name: "invalid tag", tags: []string{"invalid"},
			domainPrefix: config.DefaultTraceDomainPrefix,
		},
		{
			name: "custom prefix", tags: []string{testutil.CorrelationTag},
			domainPrefix: "teller-trace", useTag: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			exporter := tracetest.NewInMemoryExporter()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			oldProvider := otel.GetTracerProvider()
			otel.SetTracerProvider(provider)
			defer func() {
				otel.SetTracerProvider(oldProvider)
				_ = provider.Shutdown(context.Background())
			}()

			handler, privateKey, _ := newTestServerWithBrokerAndPrefix(t, brokerFunc(
				func(context.Context, webhook.EmailEvent) webhook.BrokerResult {
					return webhook.BrokerResult{Outcome: webhook.BrokerForwarded}
				}), test.domainPrefix)
			var document map[string]any
			if err := json.Unmarshal([]byte(testutil.MailPaceBody(t, "email.delivered")), &document); err != nil {
				t.Fatal(err)
			}
			document["payload"].(map[string]any)["tags"] = test.tags
			body, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, testutil.SignedWebhookRequest(t, privateKey, string(body)))
			if response.Code != http.StatusNoContent {
				t.Fatalf("response = %d", response.Code)
			}

			spans := exporter.GetSpans()
			if len(spans) != 1 {
				t.Fatalf("span count = %d, want 1", len(spans))
			}
			stableID := spans[0].SpanContext.TraceID().String()
			if test.useTag {
				stableID = webhook.SelectCorrelationTag(test.tags).ID
			}
			wantBucket := telemetry.TraceSampleBucket(test.domainPrefix, stableID)
			attributes := make(map[attribute.Key]attribute.Value)
			for _, item := range spans[0].Attributes {
				attributes[item.Key] = item.Value
			}
			if attributes["telemetry.class"].AsString() != "mail" ||
				attributes["telemetry.sample.bucket"].AsInt64() != int64(wantBucket) {
				t.Fatalf("unexpected sampling attributes: %+v", attributes)
			}
		})
	}
}

func TestHealthAndRouting(t *testing.T) {
	handler, _, _ := newTestServer(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || response.Body.String() != "ok\n" {
			t.Fatalf("%s response = %d %q", path, response.Code, response.Body.String())
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/webhooks/mailpace", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET webhook response = %d, want 405", response.Code)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/webhooks/other", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown provider response = %d, want 404", response.Code)
	}
}
