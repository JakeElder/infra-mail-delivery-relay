package telemetry

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/e2ebaggage"
	"infra-mail-delivery-relay/internal/logging"

	"go.opentelemetry.io/contrib/processors/baggagecopy"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type Telemetry struct {
	traces  *sdktrace.TracerProvider
	logs    *log.LoggerProvider
	metrics *sdkmetric.MeterProvider
	Meter   metric.Meter
}

func Setup(
	ctx context.Context,
	settings config.Config,
	stdout io.Writer,
) (*slog.Logger, *Telemetry, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	if !settings.OTELEnabled {
		return logging.New(stdout, settings.LogLevel, config.IsTerminal(stdout), nil),
			&Telemetry{Meter: otel.Meter("infra-mail-delivery-relay")}, nil
	}

	// Later detectors override earlier resource attributes; env is last.
	res, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", settings.OTELServiceName),
			attribute.String("deployment.environment.name", environmentName()),
			attribute.String("oo.stream", "apps"),
		),
		resource.WithHost(),
		resource.WithProcess(),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, nil, err
	}
	traceExporter, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(settings.OTELExporterEndpoint+"/v1/traces"),
	)
	if err != nil {
		return nil, nil, err
	}
	traces := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(traceExporter),
		sdktrace.WithSpanProcessor(baggagecopy.NewSpanProcessor(e2ebaggage.Valid)),
		sdktrace.WithResource(res),
	)
	logExporter, err := otlploghttp.New(ctx,
		otlploghttp.WithEndpointURL(settings.OTELExporterEndpoint+"/v1/logs"),
	)
	if err != nil {
		_ = traces.Shutdown(context.Background())
		return nil, nil, err
	}
	batch := log.NewBatchProcessor(logExporter)
	logs := log.NewLoggerProvider(
		log.WithResource(res),
		log.WithProcessor(&logging.LowercaseSeverityProcessor{Next: batch}),
	)
	metricExporter, err := otlpmetrichttp.New(ctx,
		otlpmetrichttp.WithEndpointURL(settings.OTELExporterEndpoint+"/v1/metrics"),
		otlpmetrichttp.WithTemporalitySelector(func(sdkmetric.InstrumentKind) metricdata.Temporality {
			return metricdata.CumulativeTemporality
		}),
	)
	if err != nil {
		_ = traces.Shutdown(context.Background())
		_ = logs.Shutdown(context.Background())
		return nil, nil, err
	}
	meters := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExporter,
			sdkmetric.WithInterval(15*time.Second))),
	)
	otel.SetTracerProvider(traces)
	otel.SetMeterProvider(meters)
	return logging.New(stdout, settings.LogLevel, config.IsTerminal(stdout), logs),
		&Telemetry{
			traces: traces, logs: logs, metrics: meters,
			Meter: meters.Meter("infra-mail-delivery-relay"),
		}, nil
}

func environmentName() string {
	// Production deployments set NODE_ENV for parity with Bun app resources.
	if value := os.Getenv("NODE_ENV"); value != "" {
		return value
	}
	return "development"
}

func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	if t.traces != nil {
		errs = append(errs, t.traces.Shutdown(ctx))
	}
	if t.logs != nil {
		errs = append(errs, t.logs.Shutdown(ctx))
	}
	if t.metrics != nil {
		errs = append(errs, t.metrics.Shutdown(ctx))
	}
	return errors.Join(errs...)
}
