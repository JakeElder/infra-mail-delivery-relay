package maileroo_test

import (
	"errors"
	"testing"
	"time"

	"infra-mail-delivery-relay/internal/maileroo"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"
)

func TestNormalizeSupportedEvents(t *testing.T) {
	provider := maileroo.New("test-secret")
	for _, test := range []struct {
		providerEvent string
		kind          webhook.EmailKind
	}{
		{providerEvent: "accepted", kind: webhook.EmailQueued},
		{providerEvent: "delivered", kind: webhook.EmailDelivered},
		{providerEvent: "rejected", kind: webhook.EmailBounced},
		{providerEvent: "deferred", kind: webhook.EmailDeferred},
		{providerEvent: "failed", kind: webhook.EmailBounced},
		{providerEvent: "complained", kind: webhook.EmailSpam},
	} {
		t.Run(test.providerEvent, func(t *testing.T) {
			event, err := provider.Normalize([]byte(testutil.MailerooBody(t, test.providerEvent)))
			if err != nil {
				t.Fatal(err)
			}
			if event.Kind != test.kind || event.ProviderID != 42 ||
				event.MessageID != "<provider-42@maileroo.com>" || event.Tag == nil {
				t.Fatalf("unexpected event: %+v", event)
			}
			if event.Tag.Raw != testutil.CorrelationTag || event.Tag.Origin != "2pm-web" ||
				event.Tag.Kind != "verification" ||
				event.Tag.ID != "019b8f10-6a7b-7c8d-9e0f-123456789abc" {
				t.Fatalf("unexpected correlation tag: %+v", event.Tag)
			}
			wantTime := time.Date(2026, 10, 26, 3, 21, 2, 0, time.UTC)
			if !event.At.Equal(wantTime) {
				t.Fatalf("at = %s, want %s", event.At, wantTime)
			}
		})
	}
}

func TestNormalizeUnsupportedEvents(t *testing.T) {
	provider := maileroo.New("test-secret")
	for _, eventName := range []string{"opened", "clicked", "unknown"} {
		t.Run(eventName, func(t *testing.T) {
			_, err := provider.Normalize([]byte(testutil.MailerooBody(t, eventName)))
			var unsupported *webhook.UnsupportedEventError
			if !errors.As(err, &unsupported) || unsupported.Event != eventName {
				t.Fatalf("error = %v, want unsupported %s", err, eventName)
			}
		})
	}
}

func TestNormalizeRejectsMalformedPayload(t *testing.T) {
	provider := maileroo.New("test-secret")
	for _, body := range []string{
		`{`,
		`{}`,
		`{"event_type":"accepted"}`,
		`{"event_type":"accepted","event_time":1,"message_id":"x"}`,
		`{"event_type":"accepted","event_time":1,"domain_id":42}`,
		`{"event_type":"accepted","domain_id":42,"message_id":"x"}`,
		`{"event_type":"accepted","event_time":1,"domain_id":42,"message_id":"x","tags":[]}`,
	} {
		if _, err := provider.Normalize([]byte(body)); err == nil {
			t.Fatalf("accepted malformed payload: %s", body)
		}
	}
}

func TestNormalizeAllowsMissingCorrelationTag(t *testing.T) {
	provider := maileroo.New("test-secret")
	event, err := provider.Normalize([]byte(`{"event_type":"delivered","event_time":1,"domain_id":42,"message_id":"x","tags":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if event.Tag != nil {
		t.Fatalf("unexpected tag: %+v", event.Tag)
	}
}

func TestVerifyRawBodySignature(t *testing.T) {
	provider := maileroo.New("test-secret")
	body := []byte(testutil.MailerooBody(t, "delivered"))
	req := testutil.SignedMailerooWebhookRequest(t, "test-secret", string(body))
	if err := provider.Verify(req.Header, body); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := provider.Verify(req.Header, append(body, ' ')); err == nil {
		t.Fatal("altered body accepted")
	}
	req.Header.Set("X-Maileroo-Signature", "not-hex")
	if err := provider.Verify(req.Header, body); err == nil {
		t.Fatal("invalid encoding accepted")
	}
	req.Header.Del("X-Maileroo-Signature")
	if err := provider.Verify(req.Header, body); err == nil {
		t.Fatal("missing signature accepted")
	}
}
