package kingsmtp_test

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"testing"
	"time"

	"infra-mail-delivery-relay/internal/kingsmtp"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"
)

func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestNormalizeSupportedEvents(t *testing.T) {
	provider := kingsmtp.New(nil)
	for _, test := range []struct {
		providerEvent string
		kind          webhook.EmailKind
	}{
		{providerEvent: "MessageSent", kind: webhook.EmailDelivered},
		{providerEvent: "MessageDelayed", kind: webhook.EmailDeferred},
		{providerEvent: "MessageHeld", kind: webhook.EmailDeferred},
		{providerEvent: "MessageDeliveryFailed", kind: webhook.EmailBounced},
		{providerEvent: "MessageBounced", kind: webhook.EmailBounced},
	} {
		t.Run(test.providerEvent, func(t *testing.T) {
			event, err := provider.Normalize([]byte(testutil.KingSMTPBody(t, test.providerEvent)))
			if err != nil {
				t.Fatal(err)
			}
			if event.Kind != test.kind || event.ProviderID != 42 ||
				event.MessageID != "<provider-42@kingmailer.org>" || event.Tag == nil {
				t.Fatalf("unexpected event: %+v", event)
			}
			if event.Tag.Raw != testutil.CorrelationTag || event.Tag.Origin != "2pm-web" ||
				event.Tag.Kind != "verification" ||
				event.Tag.ID != "019b8f10-6a7b-7c8d-9e0f-123456789abc" {
				t.Fatalf("unexpected correlation tag: %+v", event.Tag)
			}
			wantTime := time.Date(2026, 10, 26, 3, 21, 2, 120000000, time.UTC)
			if !event.At.Equal(wantTime) {
				t.Fatalf("at = %s, want %s", event.At, wantTime)
			}
		})
	}
}

func TestNormalizeUnsupportedEvents(t *testing.T) {
	provider := kingsmtp.New(nil)
	for _, eventName := range []string{"MessageOpened", "MessageClicked", "unknown"} {
		t.Run(eventName, func(t *testing.T) {
			_, err := provider.Normalize([]byte(testutil.KingSMTPBody(t, eventName)))
			var unsupported *webhook.UnsupportedEventError
			if !errors.As(err, &unsupported) || unsupported.Event != eventName {
				t.Fatalf("error = %v, want unsupported %s", err, eventName)
			}
		})
	}
}

func TestNormalizeRejectsMalformedPayload(t *testing.T) {
	provider := kingsmtp.New(nil)
	for _, body := range []string{
		`{`,
		`{}`,
		`{"event":"MessageSent"}`,
		`{"event":"MessageSent","timestamp":1792984862.12}`,
		`{"event":"MessageSent","timestamp":1792984862.12,"payload":{"message":{"id":42}}}`,
		`{"event":"MessageSent","timestamp":1792984862.12,"payload":{"message":{"message_id":"<x@y>"}}}`,
		`{"event":"MessageSent","timestamp":1792984862.12,"payload":{"message":{"id":0,"message_id":"<x@y>"}}}`,
		`{"event":"MessageSent","timestamp":1792984862.12,"payload":{"message":{"id":42,"message_id":" "}}}`,
		`{"event":"MessageSent","payload":{"message":{"id":42,"message_id":"<x@y>"}}}`,
	} {
		if _, err := provider.Normalize([]byte(body)); err == nil {
			t.Fatalf("accepted malformed payload: %s", body)
		}
	}
}

func TestNormalizeAllowsMissingCorrelationTag(t *testing.T) {
	provider := kingsmtp.New(nil)
	event, err := provider.Normalize([]byte(`{"event":"MessageSent","timestamp":1792984862.12,"payload":{"message":{"id":42,"message_id":"<x@y>"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if event.Tag != nil {
		t.Fatalf("unexpected tag: %+v", event.Tag)
	}
}

func TestVerifyRawBodySignature(t *testing.T) {
	key := testKey(t)
	provider := kingsmtp.New(&key.PublicKey)
	body := []byte(testutil.KingSMTPBody(t, "MessageSent"))
	req := testutil.SignedKingSMTPWebhookRequest(t, key, string(body))
	if err := provider.Verify(req.Header, body); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := provider.Verify(req.Header, append(body, ' ')); err == nil {
		t.Fatal("altered body accepted")
	}
	req.Header.Set("X-Postal-Signature", "not-base64")
	if err := provider.Verify(req.Header, body); err == nil {
		t.Fatal("invalid encoding accepted")
	}
	req.Header.Del("X-Postal-Signature")
	if err := provider.Verify(req.Header, body); err == nil {
		t.Fatal("missing signature accepted")
	}
}
