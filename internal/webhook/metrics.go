package webhook

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	InstrumentWebhookEvents    = "mail.webhook.events"
	InstrumentWebhookRejected  = "mail.webhook.rejected"
	InstrumentDeliveryOutcomes = "mail.delivery.outcomes"
)

type Metrics struct {
	webhookEvents    metric.Int64Counter
	webhookRejected  metric.Int64Counter
	deliveryOutcomes metric.Int64Counter
}

func NewMetrics(meter metric.Meter) (*Metrics, error) {
	m := &Metrics{}
	var err error
	if m.webhookEvents, err = meter.Int64Counter(InstrumentWebhookEvents,
		metric.WithDescription("Normalized delivery webhook events")); err != nil {
		return nil, err
	}
	if m.webhookRejected, err = meter.Int64Counter(InstrumentWebhookRejected,
		metric.WithDescription("Delivery webhooks rejected before forwarding")); err != nil {
		return nil, err
	}
	if m.deliveryOutcomes, err = meter.Int64Counter(InstrumentDeliveryOutcomes,
		metric.WithDescription("Normalized delivery forwarding outcomes")); err != nil {
		return nil, err
	}
	return m, nil
}

func correlationLabels(app, messageKind string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("mail.app", app),
		attribute.String("mail.message.kind", messageKind),
	}
}

func (m *Metrics) received(
	ctx context.Context,
	esp, app, messageKind string,
	kind EmailKind,
) {
	if m == nil {
		return
	}
	attrs := append(correlationLabels(app, messageKind),
		attribute.String("mail.esp", esp),
		attribute.String("mail.event.kind", string(kind)),
	)
	m.webhookEvents.Add(ctx, 1, metric.WithAttributes(attrs...))
}

func (m *Metrics) rejected(ctx context.Context, esp, reason string) {
	if m == nil {
		return
	}
	m.webhookRejected.Add(ctx, 1, metric.WithAttributes(
		attribute.String("mail.esp", esp),
		attribute.String("mail.reason", reason),
	))
}

func (m *Metrics) delivery(
	ctx context.Context,
	app, messageKind, target string,
	kind EmailKind,
	outcome BrokerOutcome,
) {
	if m == nil {
		return
	}
	attrs := append(correlationLabels(app, messageKind),
		attribute.String("mail.target", target),
		attribute.String("mail.event.kind", string(kind)),
		attribute.String("mail.result", string(outcome)),
	)
	m.deliveryOutcomes.Add(ctx, 1, metric.WithAttributes(attrs...))
}
