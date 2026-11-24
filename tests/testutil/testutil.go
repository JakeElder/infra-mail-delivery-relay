package testutil

import (
	"crypto"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const CorrelationTag = "2pm-web:verification:019b8f10-6a7b-7c8d-9e0f-123456789abc"

const KingSMTPTestPublicKeyPEM = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAv5P8S6Ja/vQPGbHS5tDr
tyaWKlMWB1u3tDDFYSs0Q4DkoeJo6qA5jsaP6rRtBbfk/Y2aHDHycpNHvqzMEYKY
15CnU9TmnqLKEFeYL/cntuJwEVDJ9P/USwyL6TjPVw8noMe7Z6Nt1jSZUkkh3x0U
soKx3u622/ydalV4SSGxoWnXkERlr/taOGPhPsavqdNPqq08nFJmpwl2/y32AKHz
kV4GF3o2zKux7eviDMRUGHakrjw1/ySRZ5ZTk5ccJ4ZMU7lqcSk1m6i9/w8wz/86
Tdoct2QJCMdhBvafjtbPeF13pSFFVTo6OckoTsYLkDL0dGxhMKTA42MD6Mc3q792
rwIDAQAB
-----END PUBLIC KEY-----
`

type TraceBucketFixture struct {
	Name         string
	DomainPrefix string
	StableID     string
	Bucket       int
}

func TraceBucketFixtures() []TraceBucketFixture {
	return []TraceBucketFixture{
		{Name: "web empty", DomainPrefix: "2pm-web-trace", StableID: "", Bucket: 5665},
		{
			Name: "web session UUID", DomainPrefix: "2pm-web-trace",
			StableID: "018f2f6c-8f8d-7b4e-9f4a-3e7a1f4d2c10", Bucket: 4876,
		},
		{
			Name: "web correlation UUID", DomainPrefix: "2pm-web-trace",
			StableID: "6f1c77a4-32a2-4f0b-bf51-4b8a2e5f9d00", Bucket: 4724,
		},
		{
			Name: "web correlation tag", DomainPrefix: "2pm-web-trace",
			StableID: "correlation-tag", Bucket: 9614,
		},
		{
			Name: "web trace ID", DomainPrefix: "2pm-web-trace",
			StableID: "4bf92f3577b34da6a225529e5d0ee3b0", Bucket: 2533,
		},
		{Name: "custom empty", DomainPrefix: "teller-trace", StableID: "", Bucket: 4443},
		{
			Name: "custom session UUID", DomainPrefix: "teller-trace",
			StableID: "018f2f6c-8f8d-7b4e-9f4a-3e7a1f4d2c10", Bucket: 7654,
		},
	}
}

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
		"MAILPACE_PUBLIC_KEY_B64":     base64.StdEncoding.EncodeToString(PublicKey()),
		"KING_SMTP_PUBLIC_KEY_PEM":    KingSMTPTestPublicKeyPEM,
		"MAILEROO_WEBHOOK_SECRET":     "maileroo-secret",
		"RESEND_WEBHOOK_SECRET":       "whsec_dGVzdC1zZWNyZXQ=",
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

func SignedMailerooWebhookRequest(
	t testing.TB,
	secret string,
	body string,
) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/maileroo", strings.NewReader(body))
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(body))
	req.Header.Set("X-Maileroo-Signature", hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func SignedKingSMTPWebhookRequest(
	t testing.TB,
	privateKey *rsa.PrivateKey,
	body string,
) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/kingsmtp", strings.NewReader(body))
	digest := sha1.Sum([]byte(body))
	signature, err := rsa.SignPKCS1v15(nil, privateKey, crypto.SHA1, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Postal-Signature", base64.StdEncoding.EncodeToString(signature))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func KingSMTPBody(t testing.TB, event string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"event":     event,
		"timestamp": 1792984862.12,
		"uuid":      "event-uuid-42",
		"payload": map[string]any{
			"message": map[string]any{
				"id":         42,
				"token":      "message-token-42",
				"message_id": "<provider-42@kingmailer.org>",
				"to":         "recipient@example.com",
				"from":       "sender@example.com",
				"subject":    "private subject",
				"tag":        CorrelationTag,
			},
			"status":  "HardFail",
			"details": "private provider response",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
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

func EspDoubleBody(t testing.TB, event string) string {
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
			"message_id": "<provider-42@esp-double.test>",
			"tags":       []string{CorrelationTag, "other"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func ResendBody(t testing.TB, event string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"type":       event,
		"created_at": "2026-10-26T03:21:02.123456789Z",
		"data": map[string]any{
			"email_id": "resend-message-42",
			"from":     "sender@example.com",
			"to":       []string{"recipient@example.com"},
			"subject":  "private subject",
			"tags": map[string]string{
				"correlation": base64.RawURLEncoding.EncodeToString([]byte(CorrelationTag)),
				"other":       "unrelated",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func MailerooBody(t testing.TB, event string) string {
	t.Helper()
	at := time.Date(2026, 10, 26, 3, 21, 2, 0, time.UTC)
	body, err := json.Marshal(map[string]any{
		"domain_id": 42,
		"event_data": map[string]any{
			"from":    "sender@example.com",
			"to":      "recipient@example.com",
			"subject": "private subject",
			"reason":  "private provider response",
		},
		"event_id":             "event-42",
		"event_time":           at.Unix(),
		"event_type":           event,
		"inserted_at":          at.Format(time.RFC3339),
		"message_id":           "<provider-42@maileroo.com>",
		"message_reference_id": "reference-42",
		"tags": []map[string]string{
			{"name": "correlation", "value": CorrelationTag},
			{"name": "other", "value": "unrelated tag"},
		},
		"user_id": 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
