# infra-mail-hooks

Receive-only ESP webhook ingress. The service authenticates MailPace requests,
normalizes `email.queued` and `email.delivered`, and emits structured logs and
traces. It does not forward events, update application delivery state, or
change suppression state.

The service is deliberately small. Its job is to establish a trustworthy,
provider-neutral representation of an ESP occurrence. Decisions that require
an application, a database, Redis, or another network call belong elsewhere.

## Principles

### Authenticate before interpreting

A webhook body is read as bytes and verified in that exact form. JSON decoding
and normalization happen only after signature verification succeeds. Reading
the body is necessary for authentication; it is not permission to inspect or
act on its contents.

Authentication failures have one fixed external response and one fixed log
reason. Adapter errors, signature bytes, and provider payload errors are not
reflected to the caller or copied into telemetry.

### Keep provider knowledge at the edge

A provider adapter owns two operations:

```go
type Provider interface {
    Verify(header http.Header, body []byte) error
    Normalize(body []byte) (EmailEvent, error)
}
```

`Verify` answers whether the raw request is authentic. `Normalize` converts a
supported provider payload into the shared event model. HTTP response policy,
event logging, tracing, and future routing remain outside the adapter.

Adding another ESP should add an adapter and route, not change the normalized
event or duplicate the HTTP boundary. Provider-specific HMAC, Ed25519, payload
envelopes, and timestamp formats do not leak beyond that seam.

### Minimize data by construction

MailPace includes recipients, subjects, and complete message bodies in its
webhook payload. The adapter does not decode those fields into application
values. They are not logged, attached to spans, or included in the normalized
event.

This is a structural boundary rather than a logging convention: fields that
are never decoded cannot accidentally be forwarded by later code. New payload
fields require the same privacy review as new log fields.

The correlation tag is an explicit exception to the general rule against
logging raw provider tags. Only the selected `origin:kind:id` tag is logged;
the complete tags array and unrelated tags are not.

### Make event mappings explicit

Normalization never guesses from a provider status string or infers a delivery
or suppression decision. Each supported provider event has a named mapping.
Unsupported authentic events are ignored rather than treated as failures.

The normalized model describes what the provider reported. It does not yet
translate that report into 2pm-web's `sent` or `failed` states. Application
state mapping, suppression policy, and brokerage are separate decisions.

### Treat redelivery as normal

ESP retries and duplicate deliveries are expected. The receive-only service
has no mutable delivery state, so repeating an authentic request has the same
HTTP result and emits another occurrence of the same telemetry event.

Future consumers must provide their own idempotency guarantees. A 204 from
this service currently means "authenticated and handled by the receive-only
boundary", not "committed to an application database".

### Keep operational contracts in one place

Environment validation, defaults, and masking share one declaration. Named
telemetry events declare their level, message, and typed payload in one
registry. The HTTP boundary owns the mapping from adapter outcomes to status
codes and sanitized log reasons.

Pure functions own parsing and normalization. The command composes config,
adapters, HTTP, and telemetry; library packages do not read process env,
install signal handlers, or start servers.

## HTTP contract

### `POST /webhooks/mailpace`

The request body is limited to 2 MiB. MailPace signs the raw request body with
Ed25519 and sends the base64 signature in `X-MailPace-Signature`. The public
key is specific to the MailPace domain and comes from `MAILPACE_PUBLIC_KEY`.

| Condition | Response | Named telemetry |
| --- | --- | --- |
| Authentic `email.queued` or `email.delivered`, valid required fields | 204 | `mail.webhook.received` |
| Authentic, well-formed event outside the supported mapping | 204 | `mail.webhook.ignored` |
| Missing, malformed, or incorrect signature | 401 | `mail.webhook.rejected` with `invalid_signature` |
| Body cannot be read within the size limit | 400 | `mail.webhook.rejected` with `invalid_payload` |
| Authentic supported event with malformed JSON or invalid required fields | 400 | `mail.webhook.rejected` with `invalid_payload` |
| Different HTTP method | 405 | None |
| Different path or provider | 404 | None |

A successful response has no body. Error responses contain only the standard
HTTP status text.

Subscribe only to `email.queued` and `email.delivered` in the MailPace UI.
`email.deferred`, `email.bounced`, and `email.spam` are still handled
defensively as unsupported events if MailPace sends them.

MailPace retries some temporary failures and can automatically disable an
endpoint after failures. No downstream failure currently exists in the
receive-only request path. Future forwarding must preserve this boundary:
once a request is authentic and valid, a subscriber or database outage must
not casually become a webhook 5xx that costs the endpoint.

### `GET /healthz` and `GET /readyz`

Both return 200 with `ok`. The service has no synchronous dependencies, so
readiness and liveness are intentionally identical. They do not test MailPace,
OpenObserve, or future subscribers.

Public TLS, ingress, and MailPace endpoint registration are deployment
concerns. The in-cluster HTTP service itself listens on `PORT`.

## Normalization contract

The shared model is:

```go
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
```

`Kind` in `EmailEvent` is the normalized provider occurrence, currently
`queued` or `delivered`. `Kind` in `CorrelationTag` is the sending
application's email category, currently `verification`. These are different
domains; neither is OTel's instrumentation scope.

### MailPace field mapping

| MailPace input | Normalized output | Rule |
| --- | --- | --- |
| `event = email.queued` | `Kind = queued` | Explicit supported mapping |
| `event = email.delivered` | `Kind = delivered` | Explicit supported mapping |
| `payload.id` | `ProviderID` | Required positive integer |
| `payload.message_id` | `MessageID` | Required non-empty opaque provider handle |
| `payload.updated_at` | `At` | Required RFC3339 timestamp, including fractional seconds when present |
| `payload.tags[]` | `Tag` | First valid correlation tag; otherwise nil |
| Other provider events | Unsupported | Return `UnsupportedEventError` |
| Recipients, subject, HTML, text, headers, and other fields | Nothing | Not decoded into the application model |

`payload.updated_at` is the provider's last-update timestamp, documented by
MailPace as typically representing a status change. It is not replaced with
`created_at` or the local receive time. The log record's own timestamp records
when this service observed the event; the normalized `at` attribute preserves
the provider timestamp.

A missing event name, missing or non-positive provider id, blank message id,
or invalid timestamp makes a supported payload invalid. Unknown JSON fields
remain ignored by design.

### Correlation tags

The producer attaches an application correlation tag to a send. MailPace
returns all send tags as an array, so normalization selects rather than assumes
that the first array entry belongs to this system.

The selected form is:

```text
origin:kind:id
2pm-web:verification:019b8f10-6a7b-7c8d-9e0f-123456789abc
```

- `origin` is the first segment and identifies the sending application.
- `id` is the last segment and is the application's opaque send identifier.
- `kind` is everything between the first and last segment. It may later
  contain additional colon-separated components.
- Empty segments do not match. Selection continues through the array until a
  valid tag is found.

The normalized `Raw`, `Origin`, `Kind`, and `ID` fields preserve both the
original selected tag and its parsed components. Parsing does not contact the
origin application or assert that the id exists.

An authentic supported event without a matching tag is still accepted in the
receive-only service. Its received log omits `tag`. Tag-based rejection or
routing is a brokerage policy, not an assumption built into normalization.

## Logging and telemetry contract

Pretty stdout is for humans; OTLP records are for querying. Both receive the
same application attributes. Stdout uses local `HH:MM:ss` time; OTLP carries
its normal timestamp and trace context. The chart sets `TZ=Asia/Bangkok` for
local-time stdout without changing OTLP timestamps.

Named events are declared in `internal/webhook/events.go`:

| `event.name` | Level | Payload contract |
| --- | --- | --- |
| `mail.webhook.received` | info | `esp`, `kind`, `messageId`, `at`, and optional `tag` |
| `mail.webhook.ignored` | info | `esp`, `providerEvent`, `reason` |
| `mail.webhook.rejected` | warn | `esp`, `reason` |

Event names are low-cardinality contracts. Occurrence-specific values belong
in attributes. The selected correlation tag and provider message id are
opaque handles; recipients, message content, credentials, raw signatures,
and raw adapter errors are never event payload fields.

Active spans add `trace_id`, `span_id`, and `trace_flags` to pretty stdout and
correlate OTLP log records. Webhook requests use a `webhooks.receive` SERVER
span with safe HTTP and ESP attributes. MailPace does not send trace context,
so its requests normally start a new root trace. Any future send-leg lookup
from provider message id to send trace is outside this service's current
receive-only implementation.

OTLP uses HTTP/protobuf. Resources include `oo.stream=apps`,
`service.name`, and `deployment.environment.name`. Host, process, then env
resource detectors follow the base attributes, so `OTEL_RESOURCE_ATTRIBUTES`
can override them. OTel log severity text is normalized to lowercase to match
the Bun services' OpenObserve records.

Shutdown stops and drains HTTP before flushing trace and log providers.

Direct-app logs must be excluded from the otel-agent filelog receiver after
OTLP verification. Otherwise OpenObserve persists one copy in `apps` and
another in `k8s_pods`. This exclusion is collector configuration, not an
application setting; `kubectl logs` and local container logs remain available.

## Configuration contract

| Key | Default | Notes |
| --- | --- | --- |
| `MAILPACE_PUBLIC_KEY` | required | Base64 Ed25519 public key from the MailPace domain; masked in reports |
| `OTEL_ENABLED` | `false` | Enables OTLP traces and logs |
| `OTEL_SERVICE_NAME` | `infra-mail-hooks` | Resource service name |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | required | Base URL, for example `http://10.10.0.141:4318` |
| `OTEL_RESOURCE_ATTRIBUTES` | empty | Standard OTel resource overrides; env detector runs last |
| `PORT` | `8080` | HTTP listen port, validated from 1 through 65535 |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `NODE_ENV` | `development` | Deployment environment resource attribute; production chart sets `production` |

`MAILPACE_PUBLIC_KEY` must decode to exactly 32 bytes. The OTLP endpoint must
be an HTTP or HTTPS URL. An explicitly empty variable is treated the same as
an unset variable.

Run the environment report with:

```sh
go run ./cmd/infra-mail-hooks check-env
```

The report masks secret material and identifies each value as `env`,
`default`, or `missing`. Defaults still appear when another key is invalid,
so one run shows the whole configuration state. `--strict` or a non-empty
`CI` makes missing or invalid required configuration exit 1. Boot uses the
same declaration and report and refuses to start with invalid configuration.

## Package and testing principles

The command lives in `cmd/infra-mail-hooks` and owns process env, signals,
composition, and shutdown. Implementation packages live under `internal`:

- `config`: env specifications, validation, defaults, masking, and reports.
- `logging`: pretty and OTLP fanout, trace decoration, and typed event emission.
- `telemetry`: OTel providers, resources, exporters, and shutdown.
- `webhook`: normalized types, correlation tags, event definitions, and HTTP.
- `mailpace`: MailPace signature verification and payload normalization.

Packages depend toward the composition root. The MailPace adapter knows the
shared webhook model; the webhook package does not import the MailPace
adapter. There is no public `pkg` API and no dependency-injection framework.

Mirrored external tests live under `tests`, with shared fixtures in
`tests/testutil`. External test packages exercise exported APIs and cannot
reach package-private implementation details. Tests use generated keys and
explicit env maps; they require no production env, network, database, or
OpenObserve instance.

```sh
go test ./...
go test -race ./...
go vet ./...
go run ./cmd/infra-mail-hooks check-env --strict
```

The test contract covers raw-body authentication, supported and unsupported
mappings, malformed payloads, correlation-tag selection, redelivery, response
codes, PII exclusion, exact pretty output, OTLP correlation, and env masking.

## Build and release

The Gitea release follows teller: vet and tests in the Go toolchain image,
svu versioning, image push to `10.10.0.31:3000/infra/infra-mail-hooks`,
changelog and chart tag bump, then a `[skip ci]` release commit. Argo CD
notices the release commit through the Gitea webhook; the runner needs no
cluster credentials.

The Docker build compiles a static, non-root distroless image. `go.mod` and
`go.sum` are copied before source so the module-download layer remains cached
when only application code changes.

The chart contains Deployment and Service only. `MAILPACE_PUBLIC_KEY` comes
from the `mail-hooks-env` secret; non-secret OTel, timezone, and environment
settings live in chart values. Public ingress, the Argo application, the
filelog exclusion, and MailPace endpoint configuration remain deployment
work outside the receive-only application scaffold.
