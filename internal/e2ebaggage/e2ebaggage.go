// Package e2ebaggage selects the validated e2e baggage entries that may
// become telemetry attributes.
package e2ebaggage

import (
	"context"
	"log/slog"
	"regexp"

	"go.opentelemetry.io/otel/baggage"
)

const (
	SuiteKey = "e2e.suite"
	RunIDKey = "e2e.run_id"
)

var (
	suiteValue = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	runIDValue = regexp.MustCompile(
		`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Valid reports whether one baggage member is an e2e entry with a valid value.
func Valid(member baggage.Member) bool {
	switch member.Key() {
	case SuiteKey:
		return suiteValue.MatchString(member.Value())
	case RunIDKey:
		return runIDValue.MatchString(member.Value())
	default:
		return false
	}
}

// Attrs returns the validated e2e entries of the context's baggage as
// slog attributes, suite first.
func Attrs(ctx context.Context) []slog.Attr {
	members := baggage.FromContext(ctx).Members()
	attrs := make([]slog.Attr, 0, len(members))
	var suite, runID *slog.Attr
	for _, member := range members {
		if !Valid(member) {
			continue
		}
		switch member.Key() {
		case SuiteKey:
			suite = attr(SuiteKey, member.Value())
		case RunIDKey:
			runID = attr(RunIDKey, member.Value())
		}
	}
	if suite != nil {
		attrs = append(attrs, *suite)
	}
	if runID != nil {
		attrs = append(attrs, *runID)
	}
	return attrs
}

func attr(key, value string) *slog.Attr {
	attribute := slog.String(key, value)
	return &attribute
}

// Context returns ctx with its baggage replaced by the validated e2e
// entries only, so arbitrary inbound baggage never enters telemetry or
// onward requests.
func Context(ctx context.Context) context.Context {
	current := baggage.FromContext(ctx)
	kept := make([]baggage.Member, 0, len(current.Members()))
	for _, member := range current.Members() {
		if Valid(member) {
			kept = append(kept, member)
		}
	}
	if len(kept) == 0 {
		return baggage.ContextWithoutBaggage(ctx)
	}
	sanitized, err := baggage.New(kept...)
	if err != nil {
		return baggage.ContextWithoutBaggage(ctx)
	}
	return baggage.ContextWithBaggage(ctx, sanitized)
}
