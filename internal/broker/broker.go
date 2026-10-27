package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/webhook"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	maxAttempts    = 3
	overallTimeout = 10 * time.Second
	requestTimeout = 2 * time.Second
	retryBase      = 200 * time.Millisecond
)

type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

type SleepFunc func(ctx context.Context, delay time.Duration) error

type Deps struct {
	Target config.Target
	Client HTTPClient
	Sleep  SleepFunc
	Jitter func() float64
}

type Broker struct {
	target config.Target
	client HTTPClient
	sleep  SleepFunc
	jitter func() float64
}

func New(deps Deps) *Broker {
	if deps.Client == nil {
		deps.Client = &http.Client{
			Timeout: requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	if deps.Sleep == nil {
		deps.Sleep = sleep
	}
	if deps.Jitter == nil {
		deps.Jitter = rand.Float64
	}
	return &Broker{
		target: deps.Target, client: deps.Client,
		sleep: deps.Sleep, jitter: deps.Jitter,
	}
}

type deliveryRequest struct {
	Tag   string `json:"tag"`
	Event string `json:"event"`
	At    string `json:"at"`
}

func (b *Broker) Forward(ctx context.Context, event webhook.EmailEvent) webhook.BrokerResult {
	var state string
	switch event.Kind {
	case webhook.EmailDelivered:
		state = "sent"
	case webhook.EmailBounced, webhook.EmailSpam:
		state = "failed"
	default:
		return webhook.BrokerResult{Outcome: webhook.BrokerIgnored, Reason: "non_terminal"}
	}
	if event.Tag == nil {
		return webhook.BrokerResult{Outcome: webhook.BrokerIgnored, Reason: "missing_tag"}
	}
	if event.Tag.Origin != b.target.Origin {
		return webhook.BrokerResult{Outcome: webhook.BrokerIgnored, Reason: "origin_mismatch"}
	}

	body, err := json.Marshal(deliveryRequest{
		Tag: event.Tag.Raw, Event: state, At: event.At.Format(time.RFC3339Nano),
	})
	if err != nil {
		return webhook.BrokerResult{
			Target: b.target.Origin, Outcome: webhook.BrokerFailed, Cause: "encode_error",
		}
	}
	ctx, cancel := context.WithTimeout(ctx, overallTimeout)
	defer cancel()

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		result := b.forwardAttempt(ctx, b.target, event.Kind, body, attempt)
		if result.Outcome != webhook.BrokerFailed || !retryable(result) || attempt == maxAttempts {
			return result
		}
		if ctx.Err() != nil {
			result.Cause = contextCause(ctx.Err())
			return result
		}
		delay := retryBase << (attempt - 1)
		delay = time.Duration(b.jitter() * float64(delay))
		if err := b.sleep(ctx, delay); err != nil {
			result.Cause = contextCause(err)
			return result
		}
	}
	panic("unreachable")
}

func (b *Broker) forwardAttempt(
	ctx context.Context,
	target config.Target,
	kind webhook.EmailKind,
	body []byte,
	attempt int,
) webhook.BrokerResult {
	route, _ := url.Parse(target.URL)
	ctx, span := otel.Tracer("infra-mail-delivery-relay").Start(
		ctx,
		"mail.delivery.forward",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("mail.target", target.Origin),
			attribute.String("mail.event.kind", string(kind)),
			attribute.Int("mail.delivery.attempt", attempt),
			attribute.String("http.request.method", http.MethodPost),
			attribute.String("server.address", route.Hostname()),
			attribute.String("url.path", route.Path),
		),
	)
	defer span.End()
	result := webhook.BrokerResult{Target: target.Origin, Attempts: attempt}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL, bytes.NewReader(body))
	if err != nil {
		result.Outcome = webhook.BrokerFailed
		result.Cause = "request_error"
		span.SetStatus(codes.Error, "delivery request construction failed")
		return result
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+target.Token)
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))

	response, err := b.client.Do(req)
	if err != nil {
		result.Outcome = webhook.BrokerFailed
		result.Cause = "request_error"
		span.SetStatus(codes.Error, "delivery request failed")
		return result
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	result.Status = response.StatusCode
	span.SetAttributes(attribute.Int("http.response.status_code", response.StatusCode))
	if response.StatusCode >= http.StatusInternalServerError {
		span.SetStatus(codes.Error, "HTTP "+strconv.Itoa(response.StatusCode))
	}

	switch response.StatusCode {
	case http.StatusNoContent:
		result.Outcome = webhook.BrokerForwarded
	case http.StatusNotFound:
		result.Outcome = webhook.BrokerRejected
		result.Reason = "unknown_tag"
	default:
		result.Outcome = webhook.BrokerFailed
		result.Cause = "http_status"
	}
	return result
}

func retryable(result webhook.BrokerResult) bool {
	return result.Cause == "request_error" || result.Status == http.StatusTooManyRequests ||
		result.Status >= http.StatusInternalServerError
}

func contextCause(err error) string {
	if errors.Is(err, context.Canceled) {
		return "context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	return "request_error"
}

func sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
