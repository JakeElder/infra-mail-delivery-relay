package e2ebaggage_test

import (
	"context"
	"testing"

	"infra-mail-delivery-relay/internal/e2ebaggage"

	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
)

const runID = "01234567-89ab-cdef-0123-456789abcdef"

func contextFromHeader(t *testing.T, header string) context.Context {
	t.Helper()
	parsed, err := baggage.Parse(header)
	if err != nil {
		t.Fatalf("parse %q: %v", header, err)
	}
	return baggage.ContextWithBaggage(context.Background(), parsed)
}

func TestValidSelectsOnlyValidatedE2EEntries(t *testing.T) {
	parsed, err := baggage.Parse(
		"e2e.suite=2pm-web-mail-flow,e2e.run_id=" + runID +
			",recipient=a@b.io,e2e.suite=UPPER")
	if err != nil {
		t.Fatal(err)
	}
	// A repeated key keeps the last member, mirroring W3C extraction.
	kept := 0
	for _, member := range parsed.Members() {
		if e2ebaggage.Valid(member) {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("valid members = %d, want 1", kept)
	}
}

func TestContextKeepsValidatedEntriesOnly(t *testing.T) {
	ctx := e2ebaggage.Context(contextFromHeader(t,
		"e2e.suite=2pm-web-mail-flow,e2e.run_id="+runID+",recipient=a@b.io"))
	carrier := propagation.MapCarrier{}
	propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	).Inject(ctx, carrier)
	if got := carrier.Get("baggage"); got !=
		"e2e.suite=2pm-web-mail-flow,e2e.run_id="+runID {
		t.Fatalf("baggage = %q", got)
	}
}

func TestContextDropsInvalidValues(t *testing.T) {
	ctx := e2ebaggage.Context(contextFromHeader(t,
		"e2e.suite=Not_A_Suite,e2e.run_id=not-a-uuid"))
	if got := baggage.FromContext(ctx).Len(); got != 0 {
		t.Fatalf("members = %d, want 0", got)
	}
}

func TestAttrsSuiteFirst(t *testing.T) {
	ctx := e2ebaggage.Context(contextFromHeader(t,
		"e2e.run_id="+runID+",e2e.suite=2pm-web-mail-flow"))
	attrs := e2ebaggage.Attrs(ctx)
	if len(attrs) != 2 {
		t.Fatalf("attrs = %v, want 2", attrs)
	}
	if attrs[0].Key != e2ebaggage.SuiteKey || attrs[1].Key != e2ebaggage.RunIDKey {
		t.Fatalf("attr order = %v", attrs)
	}
	if attrs[1].Value.String() != runID {
		t.Fatalf("run id attr = %v", attrs[1])
	}
}
