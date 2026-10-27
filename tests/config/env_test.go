package config_test

import (
	"bytes"
	"crypto/ed25519"
	"log/slog"
	"strings"
	"testing"

	"infra-mail-hooks/internal/config"
	"infra-mail-hooks/tests/testutil"
)

func TestEvaluateEnvDefaultsAndMasking(t *testing.T) {
	settings, report := config.Evaluate(testutil.Lookup(testutil.ValidEnv()))
	if !report.OK() {
		t.Fatalf("unexpected errors: %v", report.Errors)
	}
	if settings.OTELEnabled || settings.OTELServiceName != "infra-mail-hooks" ||
		settings.Port != 8080 || settings.LogLevel != slog.LevelInfo ||
		settings.BrokerConfigPath != "/etc/infra-mail-hooks/consumers.json" {
		t.Fatalf("unexpected defaults: %+v", settings)
	}
	if len(settings.MailPacePublicKey) != ed25519.PublicKeySize {
		t.Fatal("public key was not decoded")
	}
	if got := report.Rows[0].Display; got != "[set, 44 chars]" {
		t.Fatalf("public key was not masked: %q", got)
	}
	if report.Rows[1].Source != config.SourceDefault || report.Rows[2].Source != config.SourceDefault {
		t.Fatal("default sources were not reported")
	}
}

func TestEvaluateEnvReportsAllFailuresAndDefaults(t *testing.T) {
	_, report := config.Evaluate(testutil.Lookup(map[string]string{
		"MAILPACE_PUBLIC_KEY": "not-base64",
		"PORT":                "70000",
		"LOG_LEVEL":           "verbose",
	}))
	if report.OK() || len(report.Errors) != 4 {
		t.Fatalf("expected four errors including the missing OTLP endpoint: %v", report.Errors)
	}
	byKey := make(map[string]config.EnvReportRow)
	for _, row := range report.Rows {
		byKey[row.Key] = row
	}
	if byKey["MAILPACE_PUBLIC_KEY"].Display != "[set, 10 chars]" {
		t.Fatalf("invalid secret was not masked: %+v", byKey["MAILPACE_PUBLIC_KEY"])
	}
	if byKey["OTEL_EXPORTER_OTLP_ENDPOINT"].Source != config.SourceMissing {
		t.Fatal("missing required value was not marked missing")
	}
	if byKey["OTEL_SERVICE_NAME"].Display != "infra-mail-hooks" {
		t.Fatal("defaults did not materialize alongside validation errors")
	}
}

func TestEvaluateEnvRejectsInvalidKeyLengthAndEndpoint(t *testing.T) {
	values := testutil.ValidEnv()
	values["MAILPACE_PUBLIC_KEY"] = "YQ=="
	values["OTEL_EXPORTER_OTLP_ENDPOINT"] = "file:///tmp/socket"
	_, report := config.Evaluate(testutil.Lookup(values))
	if len(report.Errors) != 2 {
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
			if strings.Contains(output.String(), testutil.ValidEnv()["MAILPACE_PUBLIC_KEY"]) {
				t.Fatal("check-env printed a secret")
			}
		})
	}
}

func TestRenderEnvReportMatchesContract(t *testing.T) {
	_, report := config.Evaluate(testutil.Lookup(map[string]string{}))
	output := config.RenderEnvReport(report, false)
	if !strings.Contains(output, "MAILPACE_PUBLIC_KEY          missing  (not set)\n") {
		t.Fatalf("unexpected report alignment:\n%s", output)
	}
	if !strings.Contains(output, "OTEL_SERVICE_NAME            default  infra-mail-hooks\n") {
		t.Fatalf("unexpected default row:\n%s", output)
	}
}
