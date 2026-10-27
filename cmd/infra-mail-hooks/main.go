package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"infra-mail-hooks/internal/broker"
	"infra-mail-hooks/internal/config"
	"infra-mail-hooks/internal/logging"
	"infra-mail-hooks/internal/mailpace"
	"infra-mail-hooks/internal/telemetry"
	"infra-mail-hooks/internal/webhook"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	lookup := func(key string) (string, bool) { return os.LookupEnv(key) }
	if len(args) > 0 && args[0] == "check-env" {
		return config.RunCheckEnv(args[1:], lookup, os.Stdout)
	}
	settings, report := config.Evaluate(lookup)
	if !report.OK() {
		_, _ = fmt.Fprint(os.Stderr, config.RenderEnvReport(report, config.IsTerminal(os.Stderr)))
		return 1
	}
	consumers, err := config.LoadConsumers(settings.BrokerConfigPath, lookup)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "consumer configuration failed: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger, telemetryProviders, err := telemetry.Setup(ctx, settings, os.Stdout)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "telemetry initialization failed")
		return 1
	}
	if settings.OTELEnabled {
		logger.Info("otel traces enabled", "endpoint", settings.OTELExporterEndpoint)
	}
	logger.Info("starting", "port", settings.Port, "env", logging.EnvReportValue(report))

	provider := mailpace.New(settings.MailPacePublicKey)
	deliveryBroker := broker.New(broker.Deps{Consumers: consumers})
	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", settings.Port),
		Handler:           webhook.NewServer(provider, deliveryBroker, logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- server.ListenAndServe()
	}()
	logger.Info("infra-mail-hooks up", "port", settings.Port)

	exitCode := 0
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed")
			exitCode = 1
			stop()
		}
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("http shutdown failed")
	}
	if err := telemetryProviders.Shutdown(shutdownCtx); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "telemetry shutdown failed")
		return 1
	}
	return exitCode
}
