# infra-mail-hooks

MailPace webhook ingress and delivery broker. It verifies signatures,
normalizes payloads, and routes terminal events to configured consumers. It
does not decode recipients or change suppression state.

## Accepted hooks

| MailPace event | Normalized kind |
| --- | --- |
| `email.queued` | `queued` |
| `email.delivered` | `delivered` |
| `email.deferred` | `deferred` |
| `email.bounced` | `bounced` |
| `email.spam` | `spam` |

Other authentic events return 204 and are ignored.

## Endpoint

```text
POST /webhooks/mailpace
Content-Type: application/json
X-MailPace-Signature: <base64 Ed25519 signature>
```

The signature covers the exact raw request body. `MAILPACE_PUBLIC_KEY` is the
base64 Ed25519 public key from the MailPace domain.

| Condition | Response |
| --- | --- |
| Supported, authentic event, ignored or accepted downstream | 204 |
| Supported event whose downstream delivery fails | 503 |
| Unsupported, authentic event | 204 |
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

## Brokerage

The correlation tag's origin selects a consumer. `delivered` maps to `sent`;
`bounced` and `spam` map to `failed`. `queued` and `deferred`, events without a
tag, and unknown origins are accepted without forwarding.

Consumers receive `{tag,event,at}` with their configured bearer token and the
current trace context. Downstream 204 acknowledges both applied and stale
events. Unknown-tag 404 is logged and acknowledged without retry. Transport
failures, 429, and 5xx receive up to three attempts with bounded backoff;
other delivery failures return 503 so provider redelivery remains possible.

The chart declares consumers in `values.yaml`:

```yaml
consumers:
  - id: "2pm-web"
    route: "http://x-2pm-web.2pm-web.svc.cluster.local:8081/api/email-events"
    tokenEnv: "2PM_WEB_BEARER_AUTH_TOKEN"
```

Helm renders this list as JSON in a mounted ConfigMap. Go loads it once at
startup using `encoding/json`, with unknown fields rejected. The consumer ID
matches the tag origin. `tokenEnv` names an environment variable; token values
stay in `mail-hooks-env`, never in the ConfigMap. A deployment checksum
restarts pods when consumer routing changes. Tokens are resolved only at
startup, so token rotation requires a rollout of both sender and receiver.

Bounced and spam events update consumer delivery state only. Suppression is a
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

- `MAILPACE_PUBLIC_KEY`: base64 Ed25519 public key.
- `OTEL_EXPORTER_OTLP_ENDPOINT`: for example `http://10.10.0.141:4318`.
- Every consumer `tokenEnv`: for example `2PM_WEB_BEARER_AUTH_TOKEN`.

Defaults: `BROKER_CONFIG_PATH=/etc/infra-mail-hooks/consumers.json`,
`OTEL_ENABLED=false`, `OTEL_SERVICE_NAME=infra-mail-hooks`, `PORT=8080`, and
`LOG_LEVEL=info`. `NODE_ENV=production` marks production
telemetry. The chart injects the public key from `mail-hooks-env`.

Inspect masked configuration with:

```sh
go run ./cmd/infra-mail-hooks check-env
go run ./cmd/infra-mail-hooks check-env --strict
```

Named webhook events are `mail.webhook.received`, `mail.webhook.ignored`, and
`mail.webhook.rejected`. Broker outcomes use `mail.delivery.forwarded`,
`mail.delivery.ignored`, `mail.delivery.rejected`, and `mail.delivery.failed`.
Logs carry opaque handles only, never recipients, content, credentials, or
unrelated tags. OTLP logs ship to the `apps` stream with trace correlation;
webhook root spans are named `POST /webhooks/mailpace` and downstream attempts
are CLIENT spans named `mail.delivery.forward`.

## Development

```sh
go test ./...
go test -race ./...
go vet ./...
```

The command is in `cmd/infra-mail-hooks`, implementation packages are in
`internal`, and mirrored external tests are in `tests`. The Gitea workflow
runs tests, versions with svu, pushes the image, and bumps the chart's image
tag. Argo CD deploys the chart, including the HTTPS-only route and certificate
for `https://infra.2pm.io/webhooks/mailpace`.
