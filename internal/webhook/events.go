package webhook

import (
	"log/slog"
	"time"

	"infra-mail-hooks/internal/logging"
)

var events = struct {
	mailWebhookReceived logging.EventDefinition[webhookReceivedPayload]
	mailWebhookIgnored  logging.EventDefinition[webhookIgnoredPayload]
	mailWebhookRejected logging.EventDefinition[webhookRejectedPayload]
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
}

type webhookReceivedPayload struct {
	esp       string
	kind      EmailKind
	messageID string
	tag       string
	at        time.Time
}

func (p webhookReceivedPayload) Attrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("esp", p.esp),
		slog.String("kind", string(p.kind)),
		slog.String("messageId", p.messageID),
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
