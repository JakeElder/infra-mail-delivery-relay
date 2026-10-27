package mailpace_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"testing"
	"time"

	"infra-mail-delivery-relay/internal/mailpace"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"
)

func TestNormalizeSupportedEvents(t *testing.T) {
	provider := mailpace.New(testutil.PublicKey())
	for _, test := range []struct {
		providerEvent string
		kind          webhook.EmailKind
	}{
		{providerEvent: "email.queued", kind: webhook.EmailQueued},
		{providerEvent: "email.delivered", kind: webhook.EmailDelivered},
		{providerEvent: "email.deferred", kind: webhook.EmailDeferred},
		{providerEvent: "email.bounced", kind: webhook.EmailBounced},
		{providerEvent: "email.spam", kind: webhook.EmailSpam},
	} {
		t.Run(test.providerEvent, func(t *testing.T) {
			event, err := provider.Normalize([]byte(testutil.MailPaceBody(t, test.providerEvent)))
			if err != nil {
				t.Fatal(err)
			}
			if event.Kind != test.kind || event.ProviderID != 42 ||
				event.MessageID != "<provider-42@mailer.mailpace.com>" || event.Tag == nil {
				t.Fatalf("unexpected event: %+v", event)
			}
			if event.Tag.Raw != testutil.CorrelationTag || event.Tag.Origin != "2pm-web" ||
				event.Tag.Kind != "verification" ||
				event.Tag.ID != "019b8f10-6a7b-7c8d-9e0f-123456789abc" {
				t.Fatalf("unexpected correlation tag: %+v", event.Tag)
			}
			wantTime := time.Date(2026, 10, 26, 3, 21, 2, 123456789, time.UTC)
			if !event.At.Equal(wantTime) {
				t.Fatalf("at = %s, want %s", event.At, wantTime)
			}
		})
	}
}

func TestNormalizeUnsupportedEvents(t *testing.T) {
	provider := mailpace.New(testutil.PublicKey())
	for _, eventName := range []string{"email.opened", "email.unknown"} {
		t.Run(eventName, func(t *testing.T) {
			_, err := provider.Normalize([]byte(testutil.MailPaceBody(t, eventName)))
			var unsupported *webhook.UnsupportedEventError
			if !errors.As(err, &unsupported) || unsupported.Event != eventName {
				t.Fatalf("error = %v, want unsupported %s", err, eventName)
			}
		})
	}
}

func TestNormalizeRejectsMalformedPayload(t *testing.T) {
	provider := mailpace.New(testutil.PublicKey())
	for _, body := range []string{
		`{`,
		`{"payload":{}}`,
		`{"event":"email.queued","payload":null}`,
		`{"event":"email.queued","payload":{"id":42,"message_id":"x","updated_at":"yesterday"}}`,
		`{"event":"email.queued","payload":{"message_id":"x","updated_at":"2026-10-26T03:21:02Z"}}`,
		`{"event":"email.queued","payload":{"id":42,"updated_at":"2026-10-26T03:21:02Z"}}`,
	} {
		if _, err := provider.Normalize([]byte(body)); err == nil {
			t.Fatalf("accepted malformed payload: %s", body)
		}
	}
}

func TestVerifyRawBodySignature(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	provider := mailpace.New(publicKey)
	body := []byte(testutil.MailPaceBody(t, "email.queued"))
	header := http.Header{}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, body))
	header.Set("X-MailPace-Signature", signature)
	if err := provider.Verify(header, body); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := provider.Verify(header, append(body, ' ')); err == nil {
		t.Fatal("altered body accepted")
	}
	header.Set("X-MailPace-Signature", "not-base64")
	if err := provider.Verify(header, body); err == nil {
		t.Fatal("invalid encoding accepted")
	}
	header.Del("X-MailPace-Signature")
	if err := provider.Verify(header, body); err == nil {
		t.Fatal("missing signature accepted")
	}
}
