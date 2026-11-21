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

	"infra-mail-delivery-relay/internal/broker"
	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/internal/espdouble"
	"infra-mail-delivery-relay/internal/kingsmtp"
	"infra-mail-delivery-relay/internal/logging"
	"infra-mail-delivery-relay/internal/maileroo"
	"infra-mail-delivery-relay/internal/mailpace"
	"infra-mail-delivery-relay/internal/resend"
	"infra-mail-delivery-relay/internal/telemetry"
	"infra-mail-delivery-relay/internal/webhook"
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger, telemetryProviders, err := telemetry.Setup(ctx, settings, os.Stdout)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "telemetry initialization failed")
		return 1
	}
	if settings.OTELEnabled {
		logger.Info("otel traces and metrics enabled", "endpoint", settings.OTELExporterEndpoint)
	}
	logger.Info("starting", "port", settings.Port, "env", logging.EnvReportValue(report))

	mailMetrics, err := webhook.NewMetrics(telemetryProviders.Meter)
	if err != nil {
		logger.Error("metrics initialization failed")
		_ = telemetryProviders.Shutdown(context.Background())
		return 1
	}
	routes := map[string]webhook.ProviderRoute{
		"esp-double": {
			Provider: espdouble.New(), SuccessStatus: http.StatusNoContent,
		},
	}
	if len(settings.MailPacePublicKey) > 0 {
		routes["mailpace"] = webhook.ProviderRoute{
			Provider: mailpace.New(settings.MailPacePublicKey), SuccessStatus: http.StatusNoContent,
		}
	}
	if settings.MailerooWebhookSecret != "" {
		routes["maileroo"] = webhook.ProviderRoute{
			Provider: maileroo.New(settings.MailerooWebhookSecret), SuccessStatus: http.StatusOK,
		}
	}
	if settings.KingSMTPPublicKey != nil {
		routes["kingsmtp"] = webhook.ProviderRoute{
			Provider: kingsmtp.New(settings.KingSMTPPublicKey), SuccessStatus: http.StatusOK,
		}
	}
	if settings.ResendWebhookSecret != "" {
		routes["resend"] = webhook.ProviderRoute{
			Provider: resend.New(settings.ResendWebhookSecret), SuccessStatus: http.StatusOK,
		}
	}
	deliveryBroker := broker.New(broker.Deps{Target: settings.Target})
	server := &http.Server{
		Addr: fmt.Sprintf(":%d", settings.Port),
		Handler: webhook.NewServer(
			routes, deliveryBroker, logger, mailMetrics, settings.TraceDomainPrefix,
		),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- server.ListenAndServe()
	}()
	logger.Info("infra-mail-delivery-relay up", "port", settings.Port)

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
