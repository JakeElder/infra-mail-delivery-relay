package mailpace

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"infra-mail-delivery-relay/internal/webhook"
)

var errInvalidSignature = errors.New("invalid webhook signature")

type Provider struct {
	publicKey ed25519.PublicKey
}

func New(publicKey ed25519.PublicKey) *Provider {
	return &Provider{publicKey: publicKey}
}

func (p *Provider) Verify(header http.Header, body []byte) error {
	signature, err := base64.StdEncoding.DecodeString(
		header.Get("X-MailPace-Signature"),
	)
	if err != nil || !ed25519.Verify(p.publicKey, body, signature) {
		return errInvalidSignature
	}
	return nil
}

type envelope struct {
	Event   string          `json:"event"`
	Payload json.RawMessage `json:"payload"`
}

// Only these fields are decoded. Recipients, subjects, and message bodies in
// the MailPace payload never enter the application or its telemetry.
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
