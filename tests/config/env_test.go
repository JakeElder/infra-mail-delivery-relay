package config_test

import (
	"bytes"
	"crypto/ed25519"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"infra-mail-delivery-relay/internal/config"
	"infra-mail-delivery-relay/tests/testutil"
)

func TestEvaluateEnvDefaultsAndReporting(t *testing.T) {
	settings, report := config.Evaluate(testutil.Lookup(testutil.ValidEnv()))
	if !report.OK() {
		t.Fatalf("unexpected errors: %v", report.Errors)
	}
	if settings.OTELEnabled || settings.OTELServiceName != "infra-mail-delivery-relay" ||
		settings.TraceDomainPrefix != config.DefaultTraceDomainPrefix ||
		settings.Port != 8080 || settings.LogLevel != slog.LevelInfo {
		t.Fatalf("unexpected defaults: %+v", settings)
	}
	if settings.Target.Origin != "2pm-web" ||
		settings.Target.URL != "http://x-2pm-web:8081/api/email-events" ||
		settings.Target.Token != "test-token" {
		t.Fatalf("unexpected target: %+v", settings.Target)
	}
	if len(settings.MailPacePublicKey) != ed25519.PublicKeySize {
		t.Fatal("public key was not decoded")
	}
	if settings.ResendWebhookSecret != testutil.ValidEnv()["RESEND_WEBHOOK_SECRET"] {
		t.Fatal("Resend webhook secret was not loaded")
	}
	if got := report.Rows[0].Display; got != testutil.ValidEnv()["MAILPACE_PUBLIC_KEY_B64"] {
		t.Fatalf("public key was not reported as plain configuration: %q", got)
	}
	byKey := make(map[string]config.EnvReportRow)
	for _, row := range report.Rows {
		byKey[row.Key] = row
	}
	if byKey["TARGET_BEARER_AUTH_TOKEN"].Display != "[set, 10 chars]" {
		t.Fatalf("target token was not masked: %+v", byKey["TARGET_BEARER_AUTH_TOKEN"])
	}
	if byKey["MAILEROO_WEBHOOK_SECRET"].Display != "[set, 15 chars]" {
		t.Fatalf("Maileroo secret was not masked: %+v", byKey["MAILEROO_WEBHOOK_SECRET"])
	}
	if byKey["RESEND_WEBHOOK_SECRET"].Display == testutil.ValidEnv()["RESEND_WEBHOOK_SECRET"] {
		t.Fatal("Resend secret was not masked")
	}
	if byKey["OTEL_ENABLED"].Source != config.SourceDefault ||
		byKey["OTEL_SERVICE_NAME"].Source != config.SourceDefault ||
		byKey["TELEMETRY_TRACE_DOMAIN_PREFIX"].Source != config.SourceDefault {
		t.Fatal("default sources were not reported")
	}
}

func TestEvaluateEnvCustomTraceDomainPrefix(t *testing.T) {
	values := testutil.ValidEnv()
	values["TELEMETRY_TRACE_DOMAIN_PREFIX"] = "teller-trace"
	settings, report := config.Evaluate(testutil.Lookup(values))
	if !report.OK() || settings.TraceDomainPrefix != "teller-trace" {
		t.Fatalf("custom trace domain prefix was not loaded: %+v, %v", settings, report.Errors)
	}

	values["TELEMETRY_TRACE_DOMAIN_PREFIX"] = " "
	_, report = config.Evaluate(testutil.Lookup(values))
	if len(report.Errors) != 1 ||
		!strings.Contains(report.Errors[0], "TELEMETRY_TRACE_DOMAIN_PREFIX: must not be empty") {
		t.Fatalf("unexpected empty prefix errors: %v", report.Errors)
	}
}

func TestEvaluateEnvReportsAllFailuresAndDefaults(t *testing.T) {
	_, report := config.Evaluate(testutil.Lookup(map[string]string{
		"MAILPACE_PUBLIC_KEY_B64": "not-base64",
		"PORT":                    "70000",
		"LOG_LEVEL":               "verbose",
	}))
	if report.OK() || len(report.Errors) != 7 {
		t.Fatalf("expected seven errors including missing target configuration: %v", report.Errors)
	}
	byKey := make(map[string]config.EnvReportRow)
	for _, row := range report.Rows {
		byKey[row.Key] = row
	}
	if byKey["MAILPACE_PUBLIC_KEY_B64"].Display != "not-base64" {
		t.Fatalf("invalid public key was not reported: %+v", byKey["MAILPACE_PUBLIC_KEY_B64"])
	}
	if byKey["OTEL_EXPORTER_OTLP_ENDPOINT"].Source != config.SourceMissing {
		t.Fatal("missing required value was not marked missing")
	}
	if byKey["OTEL_SERVICE_NAME"].Display != "infra-mail-delivery-relay" {
		t.Fatal("defaults did not materialize alongside validation errors")
	}
}

func TestEvaluateEnvAllowsESPOnlyConfiguration(t *testing.T) {
	values := testutil.ValidEnv()
	for _, key := range []string{
		"MAILPACE_PUBLIC_KEY_B64", "KING_SMTP_PUBLIC_KEY_PEM",
		"MAILEROO_WEBHOOK_SECRET", "RESEND_WEBHOOK_SECRET",
	} {
		delete(values, key)
	}
	settings, report := config.Evaluate(testutil.Lookup(values))
	if !report.OK() {
		t.Fatalf("ESP-only configuration failed: %v", report.Errors)
	}
	if len(settings.MailPacePublicKey) != 0 || settings.KingSMTPPublicKey != nil ||
		settings.MailerooWebhookSecret != "" || settings.ResendWebhookSecret != "" {
		t.Fatalf("unexpected real-provider configuration: %+v", settings)
	}
}

func TestEvaluateEnvRejectsCredentialedTargetURL(t *testing.T) {
	values := testutil.ValidEnv()
	values["TARGET_URL"] = "https://token@example.com/events"
	_, report := config.Evaluate(testutil.Lookup(values))
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "must not contain credentials") {
		t.Fatalf("expected credentialed target error: %v", report.Errors)
	}
}

func TestEvaluateEnvRejectsInvalidKeyLengthAndEndpoint(t *testing.T) {
	values := testutil.ValidEnv()
	values["MAILPACE_PUBLIC_KEY_B64"] = "YQ=="
	values["KING_SMTP_PUBLIC_KEY_PEM"] = "not-pem"
	values["OTEL_EXPORTER_OTLP_ENDPOINT"] = "file:///tmp/socket"
	_, report := config.Evaluate(testutil.Lookup(values))
	if len(report.Errors) != 3 {
		t.Fatalf("expected key and endpoint errors: %v", report.Errors)
	}
}

func TestRunCheckEnvStrictAndCI(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		env  map[string]string
		want int
	}{
		{name: "valid", env: testutil.ValidEnv(), want: 0},
		{name: "missing non-strict", env: map[string]string{}, want: 0},
		{name: "missing strict", args: []string{"--strict"}, env: map[string]string{}, want: 1},
		{name: "missing CI", env: map[string]string{"CI": "true"}, want: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if got := config.RunCheckEnv(test.args, testutil.Lookup(test.env), &output); got != test.want {
				t.Fatalf("exit = %d, want %d", got, test.want)
			}
			if strings.Contains(output.String(), testutil.ValidEnv()["TARGET_BEARER_AUTH_TOKEN"]) {
				t.Fatal("check-env printed the target token")
			}
		})
	}
}

func TestRenderEnvReportMatchesContract(t *testing.T) {
	_, report := config.Evaluate(testutil.Lookup(map[string]string{}))
	output := config.RenderEnvReport(report, false)
	width := len("TELEMETRY_TRACE_DOMAIN_PREFIX")
	missing := fmt.Sprintf("%-*s  %-7s  %s\n",
		width, "ACCEPT_ORIGIN", config.SourceMissing, "(not set)")
	if !strings.Contains(output, missing) {
		t.Fatalf("unexpected report alignment:\n%s", output)
	}
	defaultRow := fmt.Sprintf("%-*s  %-7s  %s\n",
		width, "OTEL_SERVICE_NAME", config.SourceDefault, "infra-mail-delivery-relay")
	if !strings.Contains(output, defaultRow) {
		t.Fatalf("unexpected default row:\n%s", output)
	}
}
