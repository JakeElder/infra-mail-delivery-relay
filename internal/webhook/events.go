package webhook

import (
	"log/slog"
	"time"

	"infra-mail-delivery-relay/internal/logging"
)

var events = struct {
	mailWebhookReceived   logging.EventDefinition[webhookReceivedPayload]
	mailWebhookIgnored    logging.EventDefinition[webhookIgnoredPayload]
	mailWebhookRejected   logging.EventDefinition[webhookRejectedPayload]
	mailDeliveryForwarded logging.EventDefinition[deliveryPayload]
	mailDeliveryIgnored   logging.EventDefinition[deliveryPayload]
	mailDeliveryRejected  logging.EventDefinition[deliveryPayload]
	mailDeliveryFailed    logging.EventDefinition[deliveryPayload]
}{
	mailWebhookReceived: logging.EventDefinition[webhookReceivedPayload]{
		Name:    "mail.webhook.received",
		Level:   slog.LevelInfo,
		Message: "mail webhook received",
	},
	mailWebhookIgnored: logging.EventDefinition[webhookIgnoredPayload]{
		Name:    "mail.webhook.ignored",
		Level:   slog.LevelInfo,
		Message: "mail webhook ignored",
	},
	mailWebhookRejected: logging.EventDefinition[webhookRejectedPayload]{
		Name:    "mail.webhook.rejected",
		Level:   slog.LevelWarn,
		Message: "mail webhook rejected",
	},
	mailDeliveryForwarded: logging.EventDefinition[deliveryPayload]{
		Name: "mail.delivery.forwarded", Level: slog.LevelInfo, Message: "mail delivery forwarded",
	},
	mailDeliveryIgnored: logging.EventDefinition[deliveryPayload]{
		Name: "mail.delivery.ignored", Level: slog.LevelInfo, Message: "mail delivery ignored",
	},
	mailDeliveryRejected: logging.EventDefinition[deliveryPayload]{
		Name: "mail.delivery.rejected", Level: slog.LevelWarn, Message: "mail delivery rejected",
	},
	mailDeliveryFailed: logging.EventDefinition[deliveryPayload]{
		Name: "mail.delivery.failed", Level: slog.LevelError, Message: "mail delivery failed",
	},
}

type webhookReceivedPayload struct {
	esp         string
	kind        EmailKind
	messageID   string
	tag         string
	app         string
	messageKind string
	at          time.Time
}

func (p webhookReceivedPayload) Attrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("esp", p.esp),
		slog.String("kind", string(p.kind)),
		slog.String("messageId", p.messageID),
		slog.String("app", p.app),
		slog.String("messageKind", p.messageKind),
		slog.String("at", p.at.Format(time.RFC3339Nano)),
	}
	if p.tag != "" {
		attrs = append(attrs, slog.String("tag", p.tag))
	}
	return attrs
}

type webhookIgnoredPayload struct {
	esp           string
	providerEvent string
	reason        string
}

func (p webhookIgnoredPayload) Attrs() []slog.Attr {
	return []slog.Attr{
		slog.String("esp", p.esp),
		slog.String("providerEvent", p.providerEvent),
		slog.String("reason", p.reason),
	}
}

type webhookRejectedPayload struct {
	esp    string
	reason string
}

func (p webhookRejectedPayload) Attrs() []slog.Attr {
	return []slog.Attr{
		slog.String("esp", p.esp),
		slog.String("reason", p.reason),
	}
}

type deliveryPayload struct {
	target      string
	kind        EmailKind
	tag         string
	app         string
	messageKind string
	reason      string
	cause       string
	attempts    int
	status      int
}

func (p deliveryPayload) Attrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("kind", string(p.kind)),
		slog.String("app", p.app),
		slog.String("messageKind", p.messageKind),
	}
	if p.target != "" {
		attrs = append(attrs, slog.String("target", p.target))
	}
	if p.tag != "" {
		attrs = append(attrs, slog.String("tag", p.tag))
	}
	if p.reason != "" {
		attrs = append(attrs, slog.String("reason", p.reason))
	}
	if p.cause != "" {
		attrs = append(attrs, slog.String("cause", p.cause))
	}
	if p.attempts > 0 {
		attrs = append(attrs, slog.Int("attempts", p.attempts))
	}
	if p.status > 0 {
		attrs = append(attrs, slog.Int("status", p.status))
	}
	return attrs
}
