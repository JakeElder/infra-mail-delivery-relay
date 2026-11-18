package espdouble

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"infra-mail-delivery-relay/internal/webhook"
)

type Provider struct{}

func New() *Provider {
	return &Provider{}
}

func (p *Provider) Verify(_ http.Header, _ []byte) error {
	return nil
}

type envelope struct {
	Event   string          `json:"event"`
	Payload json.RawMessage `json:"payload"`
}

// Only these fields are decoded. Recipients, subjects, and message bodies in
// the ESP double payload never enter the application or its telemetry.
type payload struct {
	ID        *int64   `json:"id"`
	UpdatedAt string   `json:"updated_at"`
	MessageID string   `json:"message_id"`
	Tags      []string `json:"tags"`
}

func (p *Provider) Normalize(body []byte) (webhook.EmailEvent, error) {
	var input envelope
	if err := json.Unmarshal(body, &input); err != nil {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	var kind webhook.EmailKind
	switch input.Event {
	case "email.queued":
		kind = webhook.EmailQueued
	case "email.delivered":
		kind = webhook.EmailDelivered
	case "email.deferred":
		kind = webhook.EmailDeferred
	case "email.bounced":
		kind = webhook.EmailBounced
	case "email.spam":
		kind = webhook.EmailSpam
	case "":
		return webhook.EmailEvent{}, errors.New("missing webhook event")
	default:
		return webhook.EmailEvent{}, &webhook.UnsupportedEventError{Event: input.Event}
	}

	var data payload
	if err := json.Unmarshal(input.Payload, &data); err != nil {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	at, err := time.Parse(time.RFC3339Nano, data.UpdatedAt)
	if err != nil || data.ID == nil || *data.ID <= 0 ||
		strings.TrimSpace(data.MessageID) == "" {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	return webhook.EmailEvent{
		Kind:       kind,
		ProviderID: *data.ID,
		MessageID:  data.MessageID,
		Tag:        webhook.SelectCorrelationTag(data.Tags),
		At:         at,
	}, nil
}
