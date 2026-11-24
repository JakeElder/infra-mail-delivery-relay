package logging_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/logging"
	"infra-mail-delivery-relay/tests/testutil"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestPrettyHandlerMatchesEventOutput(t *testing.T) {
	var output bytes.Buffer
	handler := logging.NewPrettyHandler(&output, slog.LevelInfo, false)
	record := slog.NewRecord(
		time.Date(2026, 10, 26, 10, 34, 35, 0, time.Local),
		slog.LevelInfo,
		"mail webhook received",
		0,
	)
	record.AddAttrs(
		slog.String("event.name", "mail.webhook.received"),
		slog.String("esp", "mailpace"),
		slog.String("kind", "delivered"),
		slog.Int("providerId", 42),
	)
	if err := handler.Handle(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	want := "[10:34:35] INFO: mail webhook received\n" +
		"    event.name: \"mail.webhook.received\"\n" +
		"    esp: \"mailpace\"\n" +
		"    kind: \"delivered\"\n" +
		"    providerId: 42\n"
	if output.String() != want {
		t.Fatalf("output mismatch\n got: %q\nwant: %q", output.String(), want)
	}
}

func TestPrettyHandlerMatchesBootEnvOutput(t *testing.T) {
	var output bytes.Buffer
	logger := logging.New(&output, slog.LevelInfo, false, nil)
	logger.Info("starting", "port", 8080, "env", logging.EnvReportValue(config.EnvReport{Rows: []config.EnvReportRow{
		{Key: "TARGET_BEARER_AUTH_TOKEN", Display: "[set, 10 chars]", Source: config.SourceEnv},
		{Key: "LOG_LEVEL", Display: "info", Source: config.SourceDefault},
	}}))
	lines := strings.Split(output.String(), "\n")
	want := []string{
		"    port: 8080",
		"    env:",
		"      \u25a0 TARGET_BEARER_AUTH_TOKEN: [set, 10 chars]",
		"      \u25a1 LOG_LEVEL: info",
	}
	for i, expected := range want {
		if lines[i+1] != expected {
			t.Fatalf("line %d = %q, want %q\nfull output:\n%s", i+2, lines[i+1], expected, output.String())
		}
	}
}

type testPayload struct {
	tag string
}

func (p testPayload) Attrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("esp", "mailpace"),
		slog.String("kind", "delivered"),
		slog.String("messageId", "message-id"),
		slog.String("at", time.Unix(0, 0).UTC().Format(time.RFC3339Nano)),
	}
	if p.tag != "" {
		attrs = append(attrs, slog.String("tag", p.tag))
	}
	return attrs
}

var testEvent = logging.EventDefinition[testPayload]{
	Name: "mail.webhook.received", Level: slog.LevelInfo, Message: "mail webhook received",
}

func TestTraceFieldsPrecedeEventFields(t *testing.T) {
	var output bytes.Buffer
	logger := logging.New(&output, slog.LevelInfo, false, nil)
	provider := sdktrace.NewTracerProvider()
	defer func() { _ = provider.Shutdown(context.Background()) }()
	ctx, span := provider.Tracer("test").Start(context.Background(), "POST /webhooks/mailpace")
	defer span.End()
	logging.Emit(ctx, logger, testEvent, testPayload{})
	logs := output.String()
	traceIndex := strings.Index(logs, "trace_id:")
	eventIndex := strings.Index(logs, "event.name:")
	if traceIndex < 0 || eventIndex < 0 || traceIndex > eventIndex {
		t.Fatalf("trace fields missing or misordered:\n%s", logs)
	}
	for _, want := range []string{
		"trace_id: \"" + span.SpanContext().TraceID().String() + "\"",
		"span_id: \"" + span.SpanContext().SpanID().String() + "\"",
		"trace_flags: \"01\"",
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs missing %q:\n%s", want, logs)
		}
	}
}

func TestE2EBaggageLabelsEveryRecord(t *testing.T) {
	var output bytes.Buffer
	logger := logging.New(&output, slog.LevelInfo, false, nil)
	header := "e2e.suite=2pm-web-mail-flow," +
		"e2e.run_id=01234567-89ab-cdef-0123-456789abcdef,recipient=a@b.io"
	parsed, err := baggage.Parse(header)
	if err != nil {
		t.Fatal(err)
	}
	ctx := baggage.ContextWithBaggage(context.Background(), parsed)
	logger.InfoContext(ctx, "webhook delivered", "event.name", "mail.webhook.delivered")
	logs := output.String()
	for _, want := range []string{
		`e2e.suite: "2pm-web-mail-flow"`,
		`e2e.run_id: "01234567-89ab-cdef-0123-456789abcdef"`,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs missing %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "recipient") {
		t.Fatalf("arbitrary baggage leaked into logs:\n%s", logs)
	}
}

type captureProcessor struct {
	records []sdklog.Record
}

func (p *captureProcessor) Enabled(context.Context, sdklog.EnabledParameters) bool {
	return true
}

func (p *captureProcessor) OnEmit(_ context.Context, record *sdklog.Record) error {
	p.records = append(p.records, record.Clone())
	return nil
}

func (p *captureProcessor) Shutdown(context.Context) error   { return nil }
func (p *captureProcessor) ForceFlush(context.Context) error { return nil }

func TestOTLPLogCorrelationAndSeverity(t *testing.T) {
	capture := &captureProcessor{}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(
		&logging.LowercaseSeverityProcessor{Next: capture},
	))
	logger := logging.New(&bytes.Buffer{}, slog.LevelInfo, false, provider)
	traces := sdktrace.NewTracerProvider()
	defer func() { _ = traces.Shutdown(context.Background()) }()
	ctx, span := traces.Tracer("test").Start(context.Background(), "POST /webhooks/mailpace")
	defer span.End()
	logging.Emit(ctx, logger, testEvent, testPayload{tag: testutil.CorrelationTag})
	if len(capture.records) != 1 {
		t.Fatalf("captured %d records, want 1", len(capture.records))
	}
	record := capture.records[0]
	if record.SeverityText() != "info" || record.Body().AsString() != "mail webhook received" {
		t.Fatalf("unexpected severity or body: %q %q", record.SeverityText(), record.Body().AsString())
	}
	if record.TraceID() != span.SpanContext().TraceID() || record.SpanID() != span.SpanContext().SpanID() {
		t.Fatal("OTLP record lost trace correlation")
	}
	attributes := map[string]string{}
	record.WalkAttributes(func(item attribute.KeyValue) bool {
		attributes[string(item.Key)] = item.Value.AsString()
		return true
	})
	if attributes["event.name"] != "mail.webhook.received" ||
		attributes["esp"] != "mailpace" || attributes["kind"] != "delivered" ||
		attributes["tag"] != testutil.CorrelationTag {
		t.Fatalf("unexpected OTLP attributes: %+v", attributes)
	}
}
