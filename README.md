# infra-mail-delivery-relay

MailPace, ESP double, Maileroo, Resend, and KingSMTP webhook ingress and
delivery relay.
Each instance normalizes payloads and forwards terminal events for one origin
to one target. Real-provider routes verify signatures; the ClusterIP-only ESP
double route is unsigned. The service does not decode recipients or change
suppression state.

## Accepted hooks

| MailPace / ESP double event | Maileroo event       | Resend event                                        | KingSMTP event                          | Normalized kind |
| --------------------------- | -------------------- | --------------------------------------------------- | --------------------------------------- | --------------- |
| `email.queued`              | `accepted`           | `email.sent`                                        | -                                       | `queued`        |
| `email.delivered`           | `delivered`          | `email.delivered`                                   | `MessageSent`                           | `delivered`     |
| `email.deferred`            | `deferred`           | `email.delivery_delayed`                            | `MessageDelayed`, `MessageHeld`         | `deferred`      |
| `email.bounced`             | `rejected`, `failed` | `email.bounced`, `email.failed`, `email.suppressed` | `MessageDeliveryFailed`, `MessageBounced` | `bounced`       |
| `email.spam`                | `complained`         | `email.complained`                                  | -                                       | `spam`          |

Other events are ignored. MailPace and ESP double acknowledge them with 204;
Maileroo, Resend, and KingSMTP use 200.

## Endpoint

```text
POST /webhooks/mailpace
Content-Type: application/json
X-MailPace-Signature: <base64 Ed25519 signature>

POST /webhooks/esp-double
Content-Type: application/json

POST /webhooks/maileroo
Content-Type: application/json
X-Maileroo-Signature: <hex HMAC-SHA256 signature>

POST /webhooks/resend
Content-Type: application/json
svix-id: <event identifier>
svix-timestamp: <Unix seconds>
svix-signature: <Svix HMAC-SHA256 signature>

POST /webhooks/kingsmtp
Content-Type: application/json
X-Postal-Signature: <base64 RSA-SHA1 signature>
```

The ESP double route accepts unsigned requests only from the private network;
it is not exposed through the public gateway. MailPace and Maileroo signatures
cover the exact raw request body.
`MAILPACE_PUBLIC_KEY_B64` is the base64 Ed25519 public key from the MailPace
domain. Maileroo uses HMAC-SHA256 with `MAILEROO_WEBHOOK_SECRET`. Resend uses
`RESEND_WEBHOOK_SECRET` to verify the Svix signed content, which binds the
event ID and timestamp to the raw body; timestamps older than five minutes are
rejected. KingSMTP signs the exact raw request body with RSA-SHA1 (PKCS#1
v1.5); `KING_SMTP_PUBLIC_KEY_PEM` is the PEM public key shown in the KingSMTP
dashboard under Webhooks.

| Condition                                        | Response                                     |
| ------------------------------------------------ | -------------------------------------------- |
| Supported event, ignored or accepted downstream  | 204 MailPace/ESP double, 200 others          |
| Supported event whose downstream delivery fails  | 503                                          |
| Unsupported event                                | 204 MailPace/ESP double, 200 others          |
| Signed malformed JSON or invalid required fields | 400                                          |
| Missing or incorrect real-provider signature     | 401                                          |
| Wrong method                                     | 405                                          |
| Wrong path                                       | 404                                          |

The request body is limited to 2 MiB. Successful responses have no body.
Redelivery is safe and produces another telemetry occurrence. Consumers own
idempotency and monotonic delivery state.

Health endpoints return `200 ok`:

```text
GET /healthz
GET /readyz
```

## Request shape

MailPace and ESP double wrap the event in `{event, payload}`. This is a minimal
accepted example; real payloads may include recipients, subjects, and message
bodies, which this service does not decode or log.

```json
{
  "event": "email.queued",
  "payload": {
    "id": 42,
    "updated_at": "2026-10-26T03:21:02.123456789Z",
    "message_id": "<provider-42@mailer.mailpace.com>",
    "tags": ["2pm-web:verification:019b8f10-6a7b-7c8d-9e0f-123456789abc"]
  }
}
```

Required payload fields are a positive integer `id`, an RFC3339 `updated_at`,
and a non-empty `message_id`. The service selects the first valid
`origin:kind:id` tag and logs it as the correlation handle. Events without a
matching tag are still accepted, but omit `tag` from their logs.

Maileroo uses a flat event envelope. This is a minimal accepted example:

```json
{
  "domain_id": 42,
  "event_time": 1792984862,
  "event_type": "delivered",
  "message_id": "<provider-42@maileroo.com>",
  "tags": [
    {
      "name": "correlation",
      "value": "2pm-web:verification:019b8f10-6a7b-7c8d-9e0f-123456789abc"
    }
  ]
}
```

Required fields are a positive integer `domain_id` and `event_time`, plus a
non-empty `message_id`. `event_time` is Unix seconds. The optional tag entry
named `correlation` uses the same `origin:kind:id` contract as MailPace.

Resend nests event data under `data`. Its `correlation` tag is the base64url
encoding of the same raw correlation tag, because Resend tag values do not
accept colons:

```json
{
  "type": "email.delivered",
  "created_at": "2026-10-26T03:21:02.123456789Z",
  "data": {
    "email_id": "resend-message-42",
    "tags": {
      "correlation": "MnBtLXdlYjp2ZXJpZmljYXRpb246MDE5YjhmMTAtNmE3Yi03YzhkLTllMGYtMTIzNDU2Nzg5YWJj"
    }
  }
}
```

Required fields are a non-empty `data.email_id` and RFC3339 `created_at`.

KingSMTP wraps the event in `{event, timestamp, payload}`; `timestamp` is Unix
seconds with a fractional part. The message carries a single `tag`, which the
producer sets to the raw correlation tag:

```json
{
  "event": "MessageSent",
  "timestamp": 1792984862.12,
  "payload": {
    "message": {
      "id": 42,
      "message_id": "<provider-42@kingmailer.org>",
      "tag": "2pm-web:verification:019b8f10-6a7b-7c8d-9e0f-123456789abc"
    }
  }
}
```

Required fields are a positive integer `payload.message.id`, a non-empty
`payload.message.message_id`, and a positive `timestamp`. The tag is optional
and uses the same `origin:kind:id` contract as MailPace.

## Relay contract

The correlation tag's origin must match `ACCEPT_ORIGIN`. `delivered` maps to
`sent`; `bounced` and `spam` map to `failed`. `queued` and `deferred`, events
without a tag, and events for other origins are accepted without forwarding.

The target receives `{tag,event,at}` with the configured bearer token and the
current trace context. A 204 acknowledges both applied and stale events.
Unknown-tag 404 is logged and acknowledged without retry. Transport failures,
429, and 5xx receive up to three attempts with bounded backoff; other delivery
failures return 503 so provider redelivery remains possible.

Bounced and spam events update target delivery state only. Suppression is a
separate producer contract because recipient data is deliberately discarded.

## Curl examples

Save the JSON above as `queued.json`, then create a delivered example:

```sh
jq '.event = "email.delivered"' queued.json > delivered.json
```

Set `QUEUED_SIGNATURE` and `DELIVERED_SIGNATURE` to base64 Ed25519 signatures
of the exact bytes in their respective files. Changing whitespace or the event
name requires a new signature.

```sh
export BASE_URL=http://localhost:8080

curl -i "$BASE_URL/webhooks/mailpace" \
  -H 'Content-Type: application/json' \
  -H "X-MailPace-Signature: $QUEUED_SIGNATURE" \
  --data-binary @queued.json

curl -i "$BASE_URL/webhooks/mailpace" \
  -H 'Content-Type: application/json' \
  -H "X-MailPace-Signature: $DELIVERED_SIGNATURE" \
  --data-binary @delivered.json

curl -i "$BASE_URL/healthz"
curl -i "$BASE_URL/readyz"
```

Expected webhook response:

```text
HTTP/1.1 204 No Content
```

## Configuration

Required:

- `ACCEPT_ORIGIN`: the correlation-tag origin accepted by this instance.
- `TARGET_URL`: absolute HTTP or HTTPS delivery endpoint, without credentials.
- `TARGET_BEARER_AUTH_TOKEN`: bearer token sent to the target.
- `OTEL_EXPORTER_OTLP_ENDPOINT`: for example `http://10.10.0.141:4318`.

The private ESP-double route is always enabled. Each real-provider route is
enabled only when its credential is present: `MAILPACE_PUBLIC_KEY_B64`,
`MAILEROO_WEBHOOK_SECRET`, `RESEND_WEBHOOK_SECRET`, or
`KING_SMTP_PUBLIC_KEY_PEM`. This allows an ESP-double-only relay without dummy
real-provider keys.

The MailPace public key is non-secret configuration. The target bearer token
and ESP shared secrets require secret storage and masked environment reporting.

Defaults: `OTEL_ENABLED=false`,
`OTEL_SERVICE_NAME=infra-mail-delivery-relay`,
`TELEMETRY_TRACE_DOMAIN_PREFIX=2pm-trace`, `PORT=8080`, and `LOG_LEVEL=info`.
`NODE_ENV=production` marks production telemetry.

Inspect masked configuration with:

```sh
go run ./cmd/infra-mail-delivery-relay check-env
go run ./cmd/infra-mail-delivery-relay check-env --strict
```

Named webhook events are `mail.webhook.received`, `mail.webhook.ignored`, and
`mail.webhook.rejected`. Delivery outcomes use `mail.delivery.forwarded`,
`mail.delivery.ignored`, `mail.delivery.rejected`, and `mail.delivery.failed`.
Logs carry opaque handles only, never recipients, content, credentials, or
unrelated tags. OTLP logs ship to the `apps` stream with trace correlation;
webhook root spans are named `POST /webhooks/mailpace`,
`POST /webhooks/maileroo`, `POST /webhooks/resend`, or `POST /webhooks/kingsmtp`. Successfully normalized
webhook roots carry `telemetry.class=mail` and `telemetry.sample.bucket`. The
bucket hashes the normalized correlation ID with the configured trace domain
prefix, or the root trace ID when no valid correlation tag is available. The
2pm-web chart sets `2pm-web-trace` to match the producer. Downstream attempts
are CLIENT spans named `mail.delivery.forward`.

OTLP metrics are `mail.webhook.events`, `mail.webhook.rejected`, and
`mail.delivery.outcomes`. Labels are bounded to ESP, target, result, reason,
and allowlisted app/message-kind dimensions parsed from the correlation tag.
Correlation IDs never become metric labels. Counters use cumulative
temporality for PromQL rates.

Inbound W3C baggage on webhook requests is extracted, reduced to the
validated e2e entries `e2e.suite` (a lowercase slug) and `e2e.run_id` (a
UUID), and re-injected toward the owned delivery target; arbitrary inbound
baggage never enters telemetry or forwarded requests. Filtered baggage span
processing and the log handler stamp those two entries on owned-service
spans and logs so runs can be filtered in OpenObserve by `e2e.suite` and
`e2e.run_id`.

## Development

```sh
go test ./...
go test -race ./...
go vet ./...
```

The command is in `cmd/infra-mail-delivery-relay`, implementation packages are
in `internal`, and mirrored external tests are in `tests`. The Gitea stage
workflow runs tests on `develop` and pushes an `<8-char-sha>` image. It does
not deploy or update a chart. A consuming application's chart owns the
instance configuration and image tag; Argo CD applies that chart, including
its public webhook route.
