package resend

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"infra-mail-delivery-relay/internal/webhook"
)

const maxSignatureAge = 5 * time.Minute

var errInvalidSignature = errors.New("invalid webhook signature")

type Provider struct {
	secret string
}

func New(secret string) *Provider {
	return &Provider{secret: secret}
}

func (p *Provider) Verify(header http.Header, body []byte) error {
	id := strings.TrimSpace(header.Get("svix-id"))
	timestamp := strings.TrimSpace(header.Get("svix-timestamp"))
	signatureHeader := strings.TrimSpace(header.Get("svix-signature"))
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if id == "" || signatureHeader == "" || err != nil {
		return errInvalidSignature
	}
	age := time.Since(time.Unix(seconds, 0))
	if age > maxSignatureAge || age < -maxSignatureAge {
		return errInvalidSignature
	}
	secret, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(p.secret, "whsec_"))
	if err != nil {
		return errInvalidSignature
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(id + "." + timestamp + "." + string(body)))
	expected := mac.Sum(nil)
	for _, candidate := range strings.Fields(signatureHeader) {
		parts := strings.SplitN(candidate, ",", 2)
		if len(parts) != 2 || parts[0] != "v1" {
			continue
		}
		received, err := base64.StdEncoding.DecodeString(parts[1])
		if err == nil && hmac.Equal(received, expected) {
			return nil
		}
	}
	return errInvalidSignature
}

// Only routing and correlation fields are decoded. Recipients, subjects, and
// provider failure details never enter the application or its telemetry.
type payload struct {
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
	Data      struct {
		EmailID string            `json:"email_id"`
		Tags    map[string]string `json:"tags"`
	} `json:"data"`
}

func (p *Provider) Normalize(body []byte) (webhook.EmailEvent, error) {
	var input payload
	if err := json.Unmarshal(body, &input); err != nil {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	var kind webhook.EmailKind
	switch input.Type {
	case "email.sent":
		kind = webhook.EmailQueued
	case "email.delivered":
		kind = webhook.EmailDelivered
	case "email.delivery_delayed":
		kind = webhook.EmailDeferred
	case "email.bounced", "email.failed", "email.suppressed":
		kind = webhook.EmailBounced
	case "email.complained":
		kind = webhook.EmailSpam
	case "":
		return webhook.EmailEvent{}, errors.New("missing webhook event")
	default:
		return webhook.EmailEvent{}, &webhook.UnsupportedEventError{Event: input.Type}
	}
	at, err := time.Parse(time.RFC3339Nano, input.CreatedAt)
	if err != nil || strings.TrimSpace(input.Data.EmailID) == "" {
		return webhook.EmailEvent{}, errors.New("invalid webhook payload")
	}
	var tag *webhook.CorrelationTag
	if encoded := input.Data.Tags["correlation"]; encoded != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(encoded); err == nil {
			tag = webhook.SelectCorrelationTag([]string{string(raw)})
		}
	}
	return webhook.EmailEvent{
		Kind:      kind,
		MessageID: input.Data.EmailID,
		Tag:       tag,
		At:        at,
	}, nil
}
