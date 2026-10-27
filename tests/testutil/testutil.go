package testutil

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const CorrelationTag = "2pm-web:verification:019b8f10-6a7b-7c8d-9e0f-123456789abc"

func Lookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

func PublicKey() ed25519.PublicKey {
	key := make([]byte, ed25519.PublicKeySize)
	for i := range key {
		key[i] = 1
	}
	return ed25519.PublicKey(key)
}

func ValidEnv() map[string]string {
	return map[string]string{
		"MAILPACE_PUBLIC_KEY":         base64.StdEncoding.EncodeToString(PublicKey()),
		"ACCEPT_ORIGIN":               "2pm-web",
		"TARGET_URL":                  "http://x-2pm-web:8081/api/email-events",
		"TARGET_BEARER_AUTH_TOKEN":    "test-token",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.10.0.141:4318",
	}
}

func SignedWebhookRequest(
	t testing.TB,
	privateKey ed25519.PrivateKey,
	body string,
) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/mailpace", strings.NewReader(body))
	signature := ed25519.Sign(privateKey, []byte(body))
	req.Header.Set("X-MailPace-Signature", base64.StdEncoding.EncodeToString(signature))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func MailPaceBody(t testing.TB, event string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"event": event,
		"payload": map[string]any{
			"status":     strings.TrimPrefix(event, "email."),
			"id":         42,
			"domain_id":  7,
			"created_at": "2026-10-26T03:20:00.000Z",
			"updated_at": "2026-10-26T03:21:02.123456789Z",
			"from":       "sender@example.com",
			"to":         "recipient@example.com",
			"subject":    "private subject",
			"htmlbody":   "<p>private html</p>",
			"textbody":   "private text",
			"message_id": "<provider-42@mailer.mailpace.com>",
			"tags":       []string{CorrelationTag, "other"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
