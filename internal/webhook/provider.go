package webhook

import (
	"net/http"
	"strings"
	"time"
)

// Provider authenticates the raw request and reduces an ESP payload to the
// provider-neutral event. Unknown payload fields are intentionally discarded.
type Provider interface {
	Verify(header http.Header, body []byte) error
	Normalize(body []byte) (EmailEvent, error)
}

type EmailKind string

const (
	EmailQueued    EmailKind = "queued"
	EmailDelivered EmailKind = "delivered"
	EmailDeferred  EmailKind = "deferred"
	EmailBounced   EmailKind = "bounced"
	EmailSpam      EmailKind = "spam"
)

type EmailEvent struct {
	Kind       EmailKind
	ProviderID int64
	MessageID  string
	Tag        *CorrelationTag
	At         time.Time
}

type CorrelationTag struct {
	Raw    string
	Origin string
	Kind   string
	ID     string
}

func SelectCorrelationTag(tags []string) *CorrelationTag {
	for _, raw := range tags {
		first := strings.IndexByte(raw, ':')
		last := strings.LastIndexByte(raw, ':')
		if first <= 0 || last <= first+1 || last == len(raw)-1 {
			continue
		}
		origin, kind, id := raw[:first], raw[first+1:last], raw[last+1:]
		if strings.TrimSpace(origin) == "" || strings.TrimSpace(kind) == "" ||
			strings.TrimSpace(id) == "" {
			continue
		}
		return &CorrelationTag{Raw: raw, Origin: origin, Kind: kind, ID: id}
	}
	return nil
}

type UnsupportedEventError struct {
	Event string
}

func (e *UnsupportedEventError) Error() string {
	return "unsupported webhook event"
}
