package broker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"infra-mail-hooks/internal/broker"
	"infra-mail-hooks/internal/config"
	"infra-mail-hooks/internal/webhook"
	"infra-mail-hooks/tests/testutil"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func event(kind webhook.EmailKind) webhook.EmailEvent {
	return webhook.EmailEvent{
		Kind: kind,
		Tag: &webhook.CorrelationTag{
			Raw: testutil.CorrelationTag, Origin: "2pm-web", Kind: "verification",
			ID: "019b8f10-6a7b-7c8d-9e0f-123456789abc",
		},
		At: time.Date(2026, 10, 26, 3, 21, 2, 123456789, time.UTC),
	}
}

func consumer(route string) config.Consumer {
	return config.Consumer{
		ID: "2pm-web", Route: route,
		TokenEnv: "2PM_WEB_BEARER_AUTH_TOKEN", Token: "test-token",
	}
}

func immediateDeps(route string) broker.Deps {
	return broker.Deps{
		Consumers: []config.Consumer{consumer(route)},
		Sleep:     func(context.Context, time.Duration) error { return nil },
		Jitter:    func() float64 { return 0 },
	}
}

func TestForwardMapsTerminalEventsAndPayload(t *testing.T) {
	for _, test := range []struct {
		kind  webhook.EmailKind
		event string
	}{
		{kind: webhook.EmailDelivered, event: "sent"},
		{kind: webhook.EmailBounced, event: "failed"},
		{kind: webhook.EmailSpam, event: "failed"},
	} {
		t.Run(string(test.kind), func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/api/email-events" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer test-token" ||
					r.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("unexpected headers: %+v", r.Header)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if len(body) != 3 || body["tag"] != testutil.CorrelationTag ||
					body["event"] != test.event || body["at"] != "2026-10-26T03:21:02.123456789Z" {
					t.Fatalf("unexpected body: %+v", body)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()

			result := broker.New(immediateDeps(server.URL+"/api/email-events")).Forward(
				context.Background(), event(test.kind),
			)
			if result.Outcome != webhook.BrokerForwarded || result.Attempts != 1 ||
				result.Status != http.StatusNoContent || result.Consumer != "2pm-web" || calls != 1 {
				t.Fatalf("unexpected result %+v, calls %d", result, calls)
			}
		})
	}
}

func TestForwardIgnoresNonTerminalOrUnroutableEvents(t *testing.T) {
	for _, test := range []struct {
		name   string
		event  webhook.EmailEvent
		reason string
	}{
		{name: "queued", event: event(webhook.EmailQueued), reason: "non_terminal"},
		{name: "deferred", event: event(webhook.EmailDeferred), reason: "non_terminal"},
		{name: "missing tag", event: func() webhook.EmailEvent {
			e := event(webhook.EmailDelivered)
			e.Tag = nil
			return e
		}(), reason: "missing_tag"},
		{name: "unknown origin", event: func() webhook.EmailEvent {
			e := event(webhook.EmailDelivered)
			e.Tag.Origin = "other-app"
			return e
		}(), reason: "unknown_origin"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				calls.Add(1)
			}))
			defer server.Close()
			result := broker.New(immediateDeps(server.URL)).Forward(context.Background(), test.event)
			if result.Outcome != webhook.BrokerIgnored || result.Reason != test.reason ||
				result.Attempts != 0 || calls.Load() != 0 {
				t.Fatalf("unexpected result %+v, calls %d", result, calls.Load())
			}
		})
	}
}

func TestForwardSelectsConsumerByTagOrigin(t *testing.T) {
	var webCalls, otherCalls int
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		webCalls++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer web.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherCalls++
		if r.Header.Get("Authorization") != "Bearer other-token" {
			t.Fatalf("wrong consumer token")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()

	deliveryBroker := broker.New(broker.Deps{Consumers: []config.Consumer{
		consumer(web.URL),
		{ID: "other-app", Route: other.URL, TokenEnv: "OTHER_TOKEN", Token: "other-token"},
	}})
	e := event(webhook.EmailDelivered)
	e.Tag.Origin = "other-app"
	result := deliveryBroker.Forward(context.Background(), e)
	if result.Outcome != webhook.BrokerForwarded || result.Consumer != "other-app" ||
		webCalls != 0 || otherCalls != 1 {
		t.Fatalf("unexpected result %+v, web %d other %d", result, webCalls, otherCalls)
	}
}

func TestForwardRetriesOnlyTransientFailures(t *testing.T) {
	for _, test := range []struct {
		name     string
		status   int
		outcome  webhook.BrokerOutcome
		attempts int
	}{
		{name: "success", status: http.StatusNoContent, outcome: webhook.BrokerForwarded, attempts: 1},
		{name: "unknown tag", status: http.StatusNotFound, outcome: webhook.BrokerRejected, attempts: 1},
		{name: "bad request", status: http.StatusBadRequest, outcome: webhook.BrokerFailed, attempts: 1},
		{name: "unauthorized", status: http.StatusUnauthorized, outcome: webhook.BrokerFailed, attempts: 1},
		{name: "unexpected success", status: http.StatusOK, outcome: webhook.BrokerFailed, attempts: 1},
		{name: "rate limited", status: http.StatusTooManyRequests, outcome: webhook.BrokerFailed, attempts: 3},
		{name: "server error", status: http.StatusInternalServerError, outcome: webhook.BrokerFailed, attempts: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(test.status)
			}))
			defer server.Close()
			var delays []time.Duration
			deps := immediateDeps(server.URL)
			deps.Jitter = func() float64 { return 1 }
			deps.Sleep = func(_ context.Context, delay time.Duration) error {
				delays = append(delays, delay)
				return nil
			}
			result := broker.New(deps).Forward(context.Background(), event(webhook.EmailDelivered))
			if result.Outcome != test.outcome || result.Attempts != test.attempts || calls != test.attempts {
				t.Fatalf("unexpected result %+v, calls %d", result, calls)
			}
			if test.attempts == 3 && fmt.Sprint(delays) != "[200ms 400ms]" {
				t.Fatalf("unexpected retry delays: %v", delays)
			}
		})
	}
}

func TestForwardDoesNotFollowRedirects(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/api/email-events" {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	result := broker.New(immediateDeps(server.URL+"/api/email-events")).Forward(
		context.Background(), event(webhook.EmailDelivered),
	)
	if result.Outcome != webhook.BrokerFailed || result.Status != http.StatusTemporaryRedirect ||
		result.Attempts != 1 || calls.Load() != 1 {
		t.Fatalf("unexpected result %+v, calls %d", result, calls.Load())
	}
}

func TestForwardRetriesRequestFailuresThenSucceeds(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	result := broker.New(immediateDeps(server.URL)).Forward(
		context.Background(), event(webhook.EmailDelivered),
	)
	if result.Outcome != webhook.BrokerForwarded || result.Attempts != 3 || calls != 3 {
		t.Fatalf("unexpected result %+v, calls %d", result, calls)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestForwardRetriesTransportFailures(t *testing.T) {
	var calls int
	deps := immediateDeps("http://consumer.invalid/events")
	deps.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("dial failed")
	})}
	result := broker.New(deps).Forward(context.Background(), event(webhook.EmailDelivered))
	if result.Outcome != webhook.BrokerFailed || result.Cause != "request_error" ||
		result.Attempts != 3 || calls != 3 {
		t.Fatalf("unexpected result %+v, calls %d", result, calls)
	}
}

func TestForwardStopsWhenRetryWaitIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	deps := immediateDeps("http://consumer.invalid/events")
	deps.Client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     make(http.Header),
		}, nil
	})}
	deps.Sleep = func(context.Context, time.Duration) error {
		cancel()
		return context.Canceled
	}
	result := broker.New(deps).Forward(ctx, event(webhook.EmailDelivered))
	if result.Outcome != webhook.BrokerFailed || result.Cause != "context_canceled" ||
		result.Attempts != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestForwardPropagatesTraceparentFromClientSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	oldProvider := otel.GetTracerProvider()
	oldPropagator := otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer func() {
		otel.SetTracerProvider(oldProvider)
		otel.SetTextMapPropagator(oldPropagator)
		_ = provider.Shutdown(context.Background())
	}()

	var traceparent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	ctx, parent := provider.Tracer("test").Start(context.Background(), "POST /webhooks/mailpace")
	result := broker.New(immediateDeps(server.URL)).Forward(ctx, event(webhook.EmailDelivered))
	parent.End()
	if result.Outcome != webhook.BrokerForwarded {
		t.Fatalf("unexpected result: %+v", result)
	}

	var client tracetest.SpanStub
	for _, span := range exporter.GetSpans() {
		if span.Name == "mail.delivery.forward" {
			client = span
		}
	}
	if client.Name == "" || client.SpanKind != trace.SpanKindClient {
		t.Fatalf("missing CLIENT span: %+v", exporter.GetSpans())
	}
	if client.Parent.SpanID() != parent.SpanContext().SpanID() ||
		client.SpanContext.TraceID() != parent.SpanContext().TraceID() {
		t.Fatalf("wrong CLIENT parentage: %+v", client)
	}
	want := fmt.Sprintf("00-%s-%s-01", client.SpanContext.TraceID(), client.SpanContext.SpanID())
	if traceparent != want {
		t.Fatalf("traceparent = %q, want %q", traceparent, want)
	}
}
