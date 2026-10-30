package webhook

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"infra-mail-delivery-relay/internal/logging"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const maxWebhookBody = 2 * 1024 * 1024

type ProviderRoute struct {
	Provider      Provider
	SuccessStatus int
}

func NewServer(routes map[string]ProviderRoute, broker Broker, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET /readyz", health)
	for esp, route := range routes {
		mux.Handle("POST /webhooks/"+esp,
			webhookTrace(esp, newProviderHandler(esp, route, broker, logger)),
		)
	}
	return mux
}

func newProviderHandler(
	esp string,
	route ProviderRoute,
	broker Broker,
	logger *slog.Logger,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
		if err != nil {
			rejectWebhook(r, logger, w, esp, "invalid_payload", http.StatusBadRequest)
			return
		}
		if err := route.Provider.Verify(r.Header, body); err != nil {
			rejectWebhook(r, logger, w, esp, "invalid_signature", http.StatusUnauthorized)
			return
		}
		event, err := route.Provider.Normalize(body)
		if err != nil {
			var unsupported *UnsupportedEventError
			if errors.As(err, &unsupported) {
				logging.Emit(r.Context(), logger, events.mailWebhookIgnored, webhookIgnoredPayload{
					esp: esp, providerEvent: unsupported.Event, reason: "unsupported_event",
				})
				w.WriteHeader(route.SuccessStatus)
				return
			}
			if esp == "maileroo" {
				logger.Info("maileroo webhook payload rejected", "body", string(body))
			}
			rejectWebhook(r, logger, w, esp, "invalid_payload", http.StatusBadRequest)
			return
		}
		span := trace.SpanFromContext(r.Context())
		span.SetAttributes(
			attribute.String("mail.event.kind", string(event.Kind)),
			attribute.String("mail.message.id", event.MessageID),
		)
		tag := ""
		if event.Tag != nil {
			tag = event.Tag.Raw
		}
		logging.Emit(r.Context(), logger, events.mailWebhookReceived, webhookReceivedPayload{
			esp: esp, kind: event.Kind, messageID: event.MessageID, tag: tag, at: event.At,
		})
		result := broker.Forward(r.Context(), event)
		payload := deliveryPayload{
			target: result.Target, kind: event.Kind, tag: tag,
			reason: result.Reason, cause: result.Cause,
			attempts: result.Attempts, status: result.Status,
		}
		switch result.Outcome {
		case BrokerForwarded:
			logging.Emit(r.Context(), logger, events.mailDeliveryForwarded, payload)
		case BrokerIgnored:
			logging.Emit(r.Context(), logger, events.mailDeliveryIgnored, payload)
		case BrokerRejected:
			logging.Emit(r.Context(), logger, events.mailDeliveryRejected, payload)
		default:
			logging.Emit(r.Context(), logger, events.mailDeliveryFailed, payload)
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(route.SuccessStatus)
	})
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

func rejectWebhook(
	r *http.Request,
	logger *slog.Logger,
	w http.ResponseWriter,
	esp string,
	reason string,
	status int,
) {
	logging.Emit(r.Context(), logger, events.mailWebhookRejected, webhookRejectedPayload{
		esp: esp, reason: reason,
	})
	http.Error(w, http.StatusText(status), status)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func webhookTrace(esp string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(
			r.Context(), propagation.HeaderCarrier(r.Header),
		)
		ctx, span := otel.Tracer("infra-mail-delivery-relay").Start(
			ctx,
			r.Method+" "+r.URL.Path,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.request.method", r.Method),
				attribute.String("http.route", r.URL.Path),
				attribute.String("url.path", r.URL.Path),
				attribute.String("mail.esp", esp),
			),
		)
		defer span.End()
		writer := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(writer, r.WithContext(ctx))
		span.SetAttributes(attribute.Int("http.response.status_code", writer.status))
		if writer.status >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, fmt.Sprintf("HTTP %d", writer.status))
		}
	})
}
