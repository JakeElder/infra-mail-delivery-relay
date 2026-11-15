package resend_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"infra-mail-delivery-relay/internal/resend"
	"infra-mail-delivery-relay/internal/webhook"
	"infra-mail-delivery-relay/tests/testutil"
)

const testSecret = "whsec_dGVzdC1zZWNyZXQ="

func signedHeader(t testing.TB, secret, body string, at time.Time) http.Header {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		t.Fatal(err)
	}
	id := "msg_2pmTest"
	timestamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(id + "." + timestamp + "." + body))
	header := http.Header{}
	header.Set("svix-id", id)
	header.Set("svix-timestamp", timestamp)
	header.Set("svix-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	return header
}

func TestNormalizeSupportedEvents(t *testing.T) {
	provider := resend.New(testSecret)
	for _, test := range []struct {
		providerEvent string
		kind          webhook.EmailKind
	}{
		{providerEvent: "email.sent", kind: webhook.EmailQueued},
		{providerEvent: "email.delivered", kind: webhook.EmailDelivered},
		{providerEvent: "email.delivery_delayed", kind: webhook.EmailDeferred},
		{providerEvent: "email.bounced", kind: webhook.EmailBounced},
		{providerEvent: "email.failed", kind: webhook.EmailBounced},
		{providerEvent: "email.suppressed", kind: webhook.EmailBounced},
		{providerEvent: "email.complained", kind: webhook.EmailSpam},
	} {
		t.Run(test.providerEvent, func(t *testing.T) {
			event, err := provider.Normalize([]byte(testutil.ResendBody(t, test.providerEvent)))
			if err != nil {
				t.Fatal(err)
			}
			if event.Kind != test.kind || event.MessageID != "resend-message-42" || event.Tag == nil {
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
	provider := resend.New(testSecret)
	for _, eventName := range []string{"email.opened", "email.clicked", "unknown"} {
		t.Run(eventName, func(t *testing.T) {
			_, err := provider.Normalize([]byte(testutil.ResendBody(t, eventName)))
			var unsupported *webhook.UnsupportedEventError
			if !errors.As(err, &unsupported) || unsupported.Event != eventName {
				t.Fatalf("error = %v, want unsupported %s", err, eventName)
			}
		})
	}
}

func TestNormalizeRejectsMalformedPayload(t *testing.T) {
	provider := resend.New(testSecret)
	for _, body := range []string{
		`{`,
		`{}`,
		`{"type":"email.delivered"}`,
		`{"type":"email.delivered","created_at":"yesterday","data":{"email_id":"x"}}`,
		`{"type":"email.delivered","created_at":"2026-10-26T03:21:02Z"}`,
		`{"type":"email.delivered","created_at":"2026-10-26T03:21:02Z","data":{"email_id":"x","tags":[]}}`,
	} {
		if _, err := provider.Normalize([]byte(body)); err == nil {
			t.Fatalf("accepted malformed payload: %s", body)
		}
	}
}

func TestNormalizeAllowsMissingOrInvalidCorrelationTag(t *testing.T) {
	provider := resend.New(testSecret)
	for _, body := range []string{
		`{"type":"email.delivered","created_at":"2026-10-26T03:21:02Z","data":{"email_id":"x","tags":null}}`,
		`{"type":"email.delivered","created_at":"2026-10-26T03:21:02Z","data":{"email_id":"x","tags":{"correlation":"not base64url!"}}}`,
	} {
		event, err := provider.Normalize([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if event.Tag != nil {
			t.Fatalf("unexpected tag: %+v", event.Tag)
		}
	}
}

func TestVerifySvixSignature(t *testing.T) {
	provider := resend.New(testSecret)
	body := testutil.ResendBody(t, "email.delivered")
	header := signedHeader(t, testSecret, body, time.Now())
	if err := provider.Verify(header, []byte(body)); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := provider.Verify(header, []byte(body+" ")); err == nil {
		t.Fatal("altered body accepted")
	}
	header.Set("svix-signature", "not-a-signature")
	if err := provider.Verify(header, []byte(body)); err == nil {
		t.Fatal("invalid signature accepted")
	}
	header.Del("svix-signature")
	if err := provider.Verify(header, []byte(body)); err == nil {
		t.Fatal("missing signature accepted")
	}
}

func TestVerifyRejectsOldAndInvalidSignatures(t *testing.T) {
	provider := resend.New(testSecret)
	body := testutil.ResendBody(t, "email.delivered")
	old := signedHeader(t, testSecret, body, time.Now().Add(-10*time.Minute))
	if err := provider.Verify(old, []byte(body)); err == nil {
		t.Fatal("stale signature accepted")
	}
	badSecret := resend.New("not-base64")
	header := signedHeader(t, testSecret, body, time.Now())
	if err := badSecret.Verify(header, []byte(body)); err == nil {
		t.Fatal("invalid secret encoding accepted")
	}
}
