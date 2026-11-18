package kingsmtp

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"infra-mail-delivery-relay/internal/webhook"
)

var errInvalidSignature = errors.New("invalid webhook signature")

type Provider struct {
	publicKey *rsa.PublicKey
}

func New(publicKey *rsa.PublicKey) *Provider {
	return &Provider{publicKey: publicKey}
}

func (p *Provider) Verify(header http.Header, body []byte) error {
	signature, err := base64.StdEncoding.DecodeString(
		header.Get("X-Postal-Signature"),
	)
	if err != nil || p.publicKey == nil {
		return errInvalidSignature
	}
	digest := sha1.Sum(body)
	if err := rsa.VerifyPKCS1v15(p.publicKey, crypto.SHA1, digest[:], signature); err != nil {
		return errInvalidSignature
	}
	return nil
}

type envelope struct {
	Event     string          `json:"event"`
	Timestamp float64         `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

// Only routing and correlation fields are decoded. Recipients, subjects, and
// provider failure details never enter the application or its telemetry.
type payload struct {
	Message struct {
		ID        *int64 `json:"id"`
		MessageID string `json:"message_id"`
		Tag       string `json:"tag"`
	} `json:"message"`
}

func (p *Provider) Normalize(body []byte) (webhook.EmailEvent, error) {
	var input envelope
	if err := json.Unmarshal(body, &input); err != nil {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	var kind webhook.EmailKind
	switch input.Event {
	case "MessageSent":
		kind = webhook.EmailDelivered
	case "MessageDelayed", "MessageHeld":
		kind = webhook.EmailDeferred
	case "MessageDeliveryFailed", "MessageBounced":
		kind = webhook.EmailBounced
	case "":
		return webhook.EmailEvent{}, errors.New("missing webhook event")
	default:
		return webhook.EmailEvent{}, &webhook.UnsupportedEventError{Event: input.Event}
	}
	var data payload
	if err := json.Unmarshal(input.Payload, &data); err != nil {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	if input.Timestamp <= 0 || data.Message.ID == nil || *data.Message.ID <= 0 ||
		strings.TrimSpace(data.Message.MessageID) == "" {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	seconds, fraction := math.Modf(input.Timestamp)
	return webhook.EmailEvent{
		Kind:       kind,
		ProviderID: *data.Message.ID,
		MessageID:  data.Message.MessageID,
		Tag:        webhook.SelectCorrelationTag([]string{data.Message.Tag}),
		At:         time.Unix(int64(seconds), int64(math.Round(fraction*1e6))*1000).UTC(),
	}, nil
}
