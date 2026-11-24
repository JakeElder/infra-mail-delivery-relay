package config

import (
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type Lookup func(string) (string, bool)

type Target struct {
	Origin string
	URL    string
	Token  string
}

const DefaultTraceDomainPrefix = "2pm-trace"

type Config struct {
	MailPacePublicKey     ed25519.PublicKey
	KingSMTPPublicKey     *rsa.PublicKey
	MailerooWebhookSecret string
	ResendWebhookSecret   string
	Target                Target
	OTELEnabled           bool
	OTELServiceName       string
	OTELExporterEndpoint  string
	TraceDomainPrefix     string
	Port                  int
	LogLevel              slog.Level
}

type envSpec struct {
	key          string
	required     bool
	defaultValue string
	hasDefault   bool
	mask         func(string) string
	parse        func(string) (any, error)
}

func maskToken(value string) string {
	return fmt.Sprintf("[set, %d chars]", len(value))
}

func parseString(value string) (any, error) {
	if strings.TrimSpace(value) == "" {
		return nil, errors.New("must not be empty")
	}
	return value, nil
}

func parseBool(value string) (any, error) {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return nil, errors.New("expected true or false")
	}
	return parsed, nil
}

func parsePort(value string) (any, error) {
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("expected a port between 1 and 65535")
	}
	return port, nil
}

func parseLogLevel(value string) (any, error) {
	switch value {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return nil, errors.New("expected debug, info, warn, or error")
	}
}

func parseEndpoint(value string) (any, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("expected an http or https URL")
	}
	return strings.TrimRight(value, "/"), nil
}

func parseTargetURL(value string) (any, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("expected an absolute http or https URL")
	}
	if parsed.User != nil {
		return nil, errors.New("must not contain credentials")
	}
	return value, nil
}

func parseOptionalPublicKey(value string) (any, error) {
	if value == "" {
		return ed25519.PublicKey(nil), nil
	}
	return parsePublicKey(value)
}

func parsePublicKey(value string) (any, error) {
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("expected a base64-encoded Ed25519 public key")
	}
	return ed25519.PublicKey(key), nil
}

func parseOptionalRSAPublicKey(value string) (any, error) {
	if value == "" {
		return (*rsa.PublicKey)(nil), nil
	}
	return parseRSAPublicKey(value)
}

func parseRSAPublicKey(value string) (any, error) {
	block, _ := pem.Decode([]byte(value))
	if block == nil {
		return nil, errors.New("expected a PEM-encoded RSA public key")
	}
	if key, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, errors.New("expected a PEM-encoded RSA public key")
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("expected a PEM-encoded RSA public key")
	}
	return key, nil
}

var envSpecs = []envSpec{
	{key: "MAILPACE_PUBLIC_KEY_B64", defaultValue: "", hasDefault: true, parse: parseOptionalPublicKey},
	{key: "KING_SMTP_PUBLIC_KEY_PEM", defaultValue: "", hasDefault: true, parse: parseOptionalRSAPublicKey},
	{key: "MAILEROO_WEBHOOK_SECRET", defaultValue: "", hasDefault: true, mask: maskToken, parse: func(value string) (any, error) { return value, nil }},
	{key: "RESEND_WEBHOOK_SECRET", defaultValue: "", hasDefault: true, mask: maskToken, parse: func(value string) (any, error) { return value, nil }},
	{key: "ACCEPT_ORIGIN", required: true, parse: parseString},
	{key: "TARGET_URL", required: true, parse: parseTargetURL},
	{key: "TARGET_BEARER_AUTH_TOKEN", required: true, mask: maskToken, parse: parseString},
	{key: "OTEL_ENABLED", defaultValue: "false", hasDefault: true, parse: parseBool},
	{key: "OTEL_SERVICE_NAME", defaultValue: "infra-mail-delivery-relay", hasDefault: true, parse: parseString},
	{key: "OTEL_EXPORTER_OTLP_ENDPOINT", required: true, parse: parseEndpoint},
	{key: "OTEL_RESOURCE_ATTRIBUTES", defaultValue: "", hasDefault: true, parse: func(value string) (any, error) { return value, nil }},
	{key: "TELEMETRY_TRACE_DOMAIN_PREFIX", defaultValue: DefaultTraceDomainPrefix, hasDefault: true, parse: parseString},
	{key: "PORT", defaultValue: "8080", hasDefault: true, parse: parsePort},
	{key: "LOG_LEVEL", defaultValue: "info", hasDefault: true, parse: parseLogLevel},
}

type EnvSource string

const (
	SourceEnv     EnvSource = "env"
	SourceDefault EnvSource = "default"
	SourceMissing EnvSource = "missing"
)

type EnvReportRow struct {
	Key     string
	Display string
	Source  EnvSource
}

type EnvReport struct {
	Rows   []EnvReportRow
	Errors []string
}

func (r EnvReport) OK() bool {
	return len(r.Errors) == 0
}

func Evaluate(lookup Lookup) (Config, EnvReport) {
	values := make(map[string]any, len(envSpecs))
	report := EnvReport{Rows: make([]EnvReportRow, 0, len(envSpecs))}
	for _, spec := range envSpecs {
		raw, present := lookup(spec.key)
		explicit := present && raw != ""
		source := SourceEnv
		display := raw
		if !explicit {
			if !spec.hasDefault {
				report.Rows = append(report.Rows, EnvReportRow{
					Key: spec.key, Display: "(not set)", Source: SourceMissing,
				})
				if spec.required {
					report.Errors = append(report.Errors, spec.key+": required but not set")
				}
				continue
			}
			raw = spec.defaultValue
			source = SourceDefault
			display = raw
		} else if spec.mask != nil {
			display = spec.mask(raw)
		}
		report.Rows = append(report.Rows, EnvReportRow{
			Key: spec.key, Display: display, Source: source,
		})
		parsed, err := spec.parse(raw)
		if err != nil {
			report.Errors = append(report.Errors, spec.key+": "+err.Error())
			continue
		}
		values[spec.key] = parsed
	}
	if !report.OK() {
		return Config{}, report
	}
	return Config{
		MailPacePublicKey:     values["MAILPACE_PUBLIC_KEY_B64"].(ed25519.PublicKey),
		KingSMTPPublicKey:     values["KING_SMTP_PUBLIC_KEY_PEM"].(*rsa.PublicKey),
		MailerooWebhookSecret: values["MAILEROO_WEBHOOK_SECRET"].(string),
		ResendWebhookSecret:   values["RESEND_WEBHOOK_SECRET"].(string),
		Target: Target{
			Origin: values["ACCEPT_ORIGIN"].(string),
			URL:    values["TARGET_URL"].(string),
			Token:  values["TARGET_BEARER_AUTH_TOKEN"].(string),
		},
		OTELEnabled:          values["OTEL_ENABLED"].(bool),
		OTELServiceName:      values["OTEL_SERVICE_NAME"].(string),
		OTELExporterEndpoint: values["OTEL_EXPORTER_OTLP_ENDPOINT"].(string),
		TraceDomainPrefix:    values["TELEMETRY_TRACE_DOMAIN_PREFIX"].(string),
		Port:                 values["PORT"].(int),
		LogLevel:             values["LOG_LEVEL"].(slog.Level),
	}, report
}

func RenderEnvReport(report EnvReport, color bool) string {
	width := 0
	for _, row := range report.Rows {
		width = max(width, len(row.Key))
	}
	var output strings.Builder
	for _, row := range report.Rows {
		line := fmt.Sprintf("%-*s  %-7s  %s", width, row.Key, row.Source, row.Display)
		if color {
			code := 31
			switch row.Source {
			case SourceEnv:
				code = 34
			case SourceDefault:
				code = 90
			}
			line = fmt.Sprintf("\x1b[%dm%s\x1b[0m", code, line)
		}
		output.WriteString(line + "\n")
	}
	return output.String()
}

func RunCheckEnv(args []string, lookup Lookup, stdout io.Writer) int {
	_, report := Evaluate(lookup)
	_, _ = io.WriteString(stdout, RenderEnvReport(report, IsTerminal(stdout)))
	strict := false
	for _, arg := range args {
		strict = strict || arg == "--strict"
	}
	ci, _ := lookup("CI")
	if (strict || ci != "") && !report.OK() {
		return 1
	}
	return 0
}

func IsTerminal(writer io.Writer) bool {
	file, ok := writer.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
