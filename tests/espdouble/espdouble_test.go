package espdouble_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"infra-mail-delivery-relay/internal/espdouble"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"
)

func TestNormalizeSupportedEvents(t *testing.T) {
	provider := espdouble.New()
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
			event, err := provider.Normalize([]byte(testutil.EspDoubleBody(t, test.providerEvent)))
			if err != nil {
				t.Fatal(err)
			}
			if event.Kind != test.kind || event.ProviderID != 42 ||
				event.MessageID != "<provider-42@esp-double.test>" || event.Tag == nil {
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
	provider := espdouble.New()
	for _, eventName := range []string{"email.opened", "email.unknown"} {
		t.Run(eventName, func(t *testing.T) {
			_, err := provider.Normalize([]byte(testutil.EspDoubleBody(t, eventName)))
			var unsupported *webhook.UnsupportedEventError
			if !errors.As(err, &unsupported) || unsupported.Event != eventName {
				t.Fatalf("error = %v, want unsupported %s", err, eventName)
			}
		})
	}
}

func TestNormalizeRejectsMalformedPayload(t *testing.T) {
	provider := espdouble.New()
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

func TestVerifyAllowsUnsignedInternalWebhooks(t *testing.T) {
	provider := espdouble.New()
	if err := provider.Verify(http.Header{}, []byte(`{"event":"email.delivered"}`)); err != nil {
		t.Fatalf("unsigned webhook rejected: %v", err)
	}
}
