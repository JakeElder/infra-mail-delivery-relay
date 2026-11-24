package logging

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/e2ebaggage"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/trace"
)

type EventPayload interface {
	Attrs() []slog.Attr
}

type EventDefinition[T EventPayload] struct {
	Name    string
	Level   slog.Level
	Message string
}

func Emit[T EventPayload](
	ctx context.Context,
	logger *slog.Logger,
	definition EventDefinition[T],
	payload T,
) {
	attrs := append(
		[]slog.Attr{slog.String("event.name", definition.Name)},
		payload.Attrs()...,
	)
	logger.LogAttrs(ctx, definition.Level, definition.Message, attrs...)
}

func New(
	writer io.Writer,
	level slog.Level,
	color bool,
	provider *log.LoggerProvider,
) *slog.Logger {
	handlers := []slog.Handler{NewPrettyHandler(writer, level, color)}
	if provider != nil {
		handlers = append(handlers, otelslog.NewHandler(
			"infra-mail-delivery-relay",
			otelslog.WithLoggerProvider(provider),
		))
	}
	return slog.New(&traceHandler{next: &fanoutHandler{handlers: handlers}})
}

type fanoutHandler struct {
	handlers []slog.Handler
}

func (h *fanoutHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, handler := range h.handlers {
		if handler.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (h *fanoutHandler) Handle(ctx context.Context, record slog.Record) error {
	var errs []error
	for _, handler := range h.handlers {
		if handler.Enabled(ctx, record.Level) {
			if err := handler.Handle(ctx, record.Clone()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (h *fanoutHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	handlers := make([]slog.Handler, 0, len(h.handlers))
	for _, handler := range h.handlers {
		handlers = append(handlers, handler.WithAttrs(attrs))
	}
	return &fanoutHandler{handlers: handlers}
}

func (h *fanoutHandler) WithGroup(name string) slog.Handler {
	handlers := make([]slog.Handler, 0, len(h.handlers))
	for _, handler := range h.handlers {
		handlers = append(handlers, handler.WithGroup(name))
	}
	return &fanoutHandler{handlers: handlers}
}

// Trace fields precede application fields, matching the pino instrumentation.
type traceHandler struct {
	next slog.Handler
}

func (h *traceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *traceHandler) Handle(ctx context.Context, record slog.Record) error {
	spanContext := trace.SpanContextFromContext(ctx)
	decorated := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	if spanContext.IsValid() {
		decorated.AddAttrs(
			slog.String("trace_id", spanContext.TraceID().String()),
			slog.String("span_id", spanContext.SpanID().String()),
			slog.String("trace_flags", fmt.Sprintf("%02x", byte(spanContext.TraceFlags()))),
		)
	}
	// Validated e2e baggage labels every record, span or not.
	decorated.AddAttrs(e2ebaggage.Attrs(ctx)...)
	record.Attrs(func(attr slog.Attr) bool {
		decorated.AddAttrs(attr)
		return true
	})
	return h.next.Handle(ctx, decorated)
}

func (h *traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceHandler{next: h.next.WithAttrs(attrs)}
}

func (h *traceHandler) WithGroup(name string) slog.Handler {
	return &traceHandler{next: h.next.WithGroup(name)}
}

type prettyHandler struct {
	writer io.Writer
	level  slog.Leveler
	color  bool
	attrs  []slog.Attr
	group  string
	mutex  *sync.Mutex
}

func NewPrettyHandler(writer io.Writer, level slog.Leveler, color bool) slog.Handler {
	return &prettyHandler{writer: writer, level: level, color: color, mutex: &sync.Mutex{}}
}

func (h *prettyHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level.Level()
}

func (h *prettyHandler) Handle(_ context.Context, record slog.Record) error {
	var output strings.Builder
	level := strings.ToUpper(record.Level.String())
	if h.color {
		code := 32
		switch {
		case record.Level >= slog.LevelError:
			code = 31
		case record.Level >= slog.LevelWarn:
			code = 33
		case record.Level < slog.LevelInfo:
			code = 36
		}
		level = fmt.Sprintf("\x1b[%dm%s\x1b[0m", code, level)
	}
	fmt.Fprintf(&output, "[%s] %s: %s\n",
		record.Time.Local().Format("15:04:05"), level, record.Message)
	for _, attr := range h.attrs {
		writePrettyAttr(&output, h.group, attr, h.color)
	}
	record.Attrs(func(attr slog.Attr) bool {
		writePrettyAttr(&output, h.group, attr, h.color)
		return true
	})
	h.mutex.Lock()
	defer h.mutex.Unlock()
	_, err := io.WriteString(h.writer, output.String())
	return err
}

func (h *prettyHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &clone
}

func (h *prettyHandler) WithGroup(name string) slog.Handler {
	clone := *h
	if clone.group != "" {
		clone.group += "."
	}
	clone.group += name
	return &clone
}

func writePrettyAttr(output *strings.Builder, prefix string, attr slog.Attr, color bool) {
	attr.Value = attr.Value.Resolve()
	key := attr.Key
	if prefix != "" {
		key = prefix + "." + key
	}
	if key == "env" && attr.Value.Kind() == slog.KindGroup {
		output.WriteString("    env:\n")
		for _, row := range attr.Value.Group() {
			fields := row.Value.Resolve().Group()
			value := groupString(fields, "value")
			source := groupString(fields, "source")
			marker := "\u25a0"
			keyCode := 37
			if source == string(config.SourceDefault) {
				marker = "\u25a1"
				keyCode = 34
			}
			if color {
				fmt.Fprintf(output, "      \x1b[90m%s\x1b[0m \x1b[%dm%s\x1b[0m: \x1b[35m%s\x1b[0m\n",
					marker, keyCode, row.Key, value)
			} else {
				fmt.Fprintf(output, "      %s %s: %s\n", marker, row.Key, value)
			}
		}
		return
	}
	if attr.Value.Kind() == slog.KindGroup {
		for _, child := range attr.Value.Group() {
			writePrettyAttr(output, key, child, color)
		}
		return
	}
	fmt.Fprintf(output, "    %s: %s\n", key, prettyValue(attr.Value))
}

func groupString(attrs []slog.Attr, key string) string {
	for _, attr := range attrs {
		if attr.Key == key {
			return attr.Value.Resolve().String()
		}
	}
	return ""
}

func prettyValue(value slog.Value) string {
	switch value.Kind() {
	case slog.KindString:
		return strconv.Quote(value.String())
	case slog.KindBool:
		return strconv.FormatBool(value.Bool())
	case slog.KindInt64:
		return strconv.FormatInt(value.Int64(), 10)
	case slog.KindUint64:
		return strconv.FormatUint(value.Uint64(), 10)
	case slog.KindFloat64:
		return strconv.FormatFloat(value.Float64(), 'g', -1, 64)
	case slog.KindTime:
		return strconv.Quote(value.Time().Format(time.RFC3339Nano))
	case slog.KindDuration:
		return value.Duration().String()
	default:
		if text, ok := value.Any().(string); ok {
			return strconv.Quote(text)
		}
		return fmt.Sprint(value.Any())
	}
}

func EnvReportValue(report config.EnvReport) slog.Value {
	rows := make([]slog.Attr, 0, len(report.Rows))
	for _, row := range report.Rows {
		rows = append(rows, slog.Attr{
			Key: row.Key,
			Value: slog.GroupValue(
				slog.String("value", row.Display),
				slog.String("source", string(row.Source)),
			),
		})
	}
	return slog.GroupValue(rows...)
}

// The Bun pino bridge writes lowercase severity text; keep OO queries uniform.
type LowercaseSeverityProcessor struct {
	Next log.Processor
}

func (p *LowercaseSeverityProcessor) Enabled(
	ctx context.Context,
	param log.EnabledParameters,
) bool {
	return p.Next.Enabled(ctx, param)
}

func (p *LowercaseSeverityProcessor) OnEmit(
	ctx context.Context,
	record *log.Record,
) error {
	record.SetSeverityText(strings.ToLower(record.SeverityText()))
	return p.Next.OnEmit(ctx, record)
}

func (p *LowercaseSeverityProcessor) Shutdown(ctx context.Context) error {
	return p.Next.Shutdown(ctx)
}

func (p *LowercaseSeverityProcessor) ForceFlush(ctx context.Context) error {
	return p.Next.ForceFlush(ctx)
}
