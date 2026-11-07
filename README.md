# infra-mail-delivery-relay

MailPace and Maileroo webhook ingress and delivery relay. Each instance
verifies signatures, normalizes payloads, and forwards terminal events for one
origin to one target. It does not decode recipients or change suppression state.

## Accepted hooks

| MailPace event | Maileroo event | Normalized kind |
| --- | --- | --- |
| `email.queued` | `accepted` | `queued` |
| `email.delivered` | `delivered` | `delivered` |
| `email.deferred` | `deferred` | `deferred` |
| `email.bounced` | `rejected`, `failed` | `bounced` |
| `email.spam` | `complained` | `spam` |

Other authentic events are ignored. MailPace acknowledges them with 204 and
Maileroo with 200.

## Endpoint

```text
POST /webhooks/mailpace
Content-Type: application/json
X-MailPace-Signature: <base64 Ed25519 signature>

POST /webhooks/maileroo
Content-Type: application/json
X-Maileroo-Signature: <hex HMAC-SHA256 signature>
```

Both signatures cover the exact raw request body. `MAILPACE_PUBLIC_KEY_B64`
is the base64 Ed25519 public key from the MailPace domain. Maileroo uses HMAC-SHA256
with `MAILEROO_WEBHOOK_SECRET`.

| Condition | Response |
| --- | --- |
| Supported, authentic event, ignored or accepted downstream | 204 MailPace, 200 Maileroo |
| Supported event whose downstream delivery fails | 503 |
| Unsupported, authentic event | 204 MailPace, 200 Maileroo |
| Signed malformed JSON or invalid required fields | 400 |
| Missing or incorrect signature | 401 |
| Wrong method | 405 |
| Wrong path | 404 |

The request body is limited to 2 MiB. Successful responses have no body.
Redelivery is safe and produces another telemetry occurrence. Consumers own
idempotency and monotonic delivery state.

Health endpoints return `200 ok`:

```text
GET /healthz
GET /readyz
```

## Request shape

MailPace wraps the event in `{event, payload}`. This is a minimal accepted
example; real payloads may include recipients, subjects, and message bodies,
which this service does not decode or log.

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

- `MAILPACE_PUBLIC_KEY_B64`: base64 Ed25519 public key.
- `MAILEROO_WEBHOOK_SECRET`: shared secret for Maileroo HMAC signatures.
- `ACCEPT_ORIGIN`: the correlation-tag origin accepted by this instance.
- `TARGET_URL`: absolute HTTP or HTTPS delivery endpoint, without credentials.
- `TARGET_BEARER_AUTH_TOKEN`: bearer token sent to the target.
- `OTEL_EXPORTER_OTLP_ENDPOINT`: for example `http://10.10.0.141:4318`.

The MailPace public key is non-secret configuration. The target bearer token
and Maileroo shared secret require secret storage and masked environment
reporting.

Defaults: `OTEL_ENABLED=false`,
`OTEL_SERVICE_NAME=infra-mail-delivery-relay`, `PORT=8080`, and
`LOG_LEVEL=info`. `NODE_ENV=production` marks production telemetry.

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
webhook root spans are named `POST /webhooks/mailpace` or
`POST /webhooks/maileroo`, and downstream attempts are CLIENT spans named
`mail.delivery.forward`.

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
