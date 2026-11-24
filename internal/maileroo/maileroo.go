package maileroo

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"infra-mail-delivery-relay/internal/webhook"
)

var errInvalidSignature = errors.New("invalid webhook signature")

type Provider struct {
	secret []byte
}

func New(secret string) *Provider {
	return &Provider{secret: []byte(secret)}
}

func (p *Provider) Verify(header http.Header, body []byte) error {
	received, err := hex.DecodeString(header.Get("X-Maileroo-Signature"))
	mac := hmac.New(sha256.New, p.secret)
	_, _ = mac.Write(body)
	if err != nil || !hmac.Equal(received, mac.Sum(nil)) {
		return errInvalidSignature
	}
	return nil
}

// Only these fields are decoded. Recipients, reasons, and engagement data in
// the Maileroo payload never enter the application or its telemetry.
type tag struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type payload struct {
	EventType string `json:"event_type"`
	EventTime int64  `json:"event_time"`
	DomainID  *int64 `json:"domain_id"`
	MessageID string `json:"message_id"`
	Tags      []tag  `json:"tags"`
}

func (p *Provider) Normalize(body []byte) (webhook.EmailEvent, error) {
	var input payload
	if err := json.Unmarshal(body, &input); err != nil {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	var kind webhook.EmailKind
	switch input.EventType {
	case "accepted":
		kind = webhook.EmailQueued
	case "delivered":
		kind = webhook.EmailDelivered
	case "rejected", "failed":
		kind = webhook.EmailBounced
	case "deferred":
		kind = webhook.EmailDeferred
	case "complained":
		kind = webhook.EmailSpam
	case "":
		return webhook.EmailEvent{}, errors.New("missing webhook event")
	default:
		return webhook.EmailEvent{}, &webhook.UnsupportedEventError{Event: input.EventType}
	}
	if input.EventTime <= 0 || input.DomainID == nil || *input.DomainID <= 0 ||
		strings.TrimSpace(input.MessageID) == "" {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	var correlationTags []string
	for _, tag := range input.Tags {
		if tag.Name == "correlation" {
			correlationTags = append(correlationTags, tag.Value)
		}
	}
	return webhook.EmailEvent{
		Kind:       kind,
		ProviderID: *input.DomainID,
		MessageID:  input.MessageID,
		Tag:        webhook.SelectCorrelationTag(correlationTags),
		At:         time.Unix(input.EventTime, 0).UTC(),
	}, nil
}
