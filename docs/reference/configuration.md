# Configuring the Tempo collector

Your activation file does double duty. The `host` and `process` sections configure the host, and everything under `config` reaches this collector. [config.example.yaml](../../config.example.yaml) gives you a complete file with placeholder values and no secrets, so copy it and make it yours.

One favor to ask before the tables: pick scope and instance IDs like you mean it. They're part of every stable fact key. If this activation replaces an older Tempo feed (in-tree or otherwise), copy the live values from that feed instead of inventing fresh ones, or Eshu will ingest the same feed twice under two identities. The values to keep equal: `host.scope.id` matches the old `scope_id`, `host.scope.kind` stays `trace_source`, `host.sourceSystem` stays `tempo`, and the activation instance ID matches the old collector instance ID. Run one collector per feed with a given identity, and don't ship the placeholders.

## Target settings

| Setting | How it behaves |
| --- | --- |
| `targets` | Required, with at least one target. |
| `targets[].provider` | Empty or `tempo`. Anything else fails closed, which catches copy-paste from sibling collectors. |
| `targets[].scope_id` | Required. The claim scope selects the target by this value. |
| `targets[].instance_id` | Required. Recorded as the fact source instance. |
| `targets[].base_url` | Required. The Tempo API origin. Requires `https://` for all non-loopback hosts; `http://` is permitted only for loopback hosts (`localhost`, `127.0.0.0/8`, `::1`, e.g., local development or a loopback sidecar proxy). |
| `targets[].path_prefix` | Optional, for Tempo mounted under a sub-path. |
| `targets[].token_env` | Optional. Names the environment variable holding the token. Empty means unauthenticated Tempo, which is a legit setup. |
| `targets[].tenant_id` | Optional literal tenant ID. |
| `targets[].tenant_id_env` | Optional. Names the environment variable holding the tenant ID, and wins over `tenant_id` when both are set. |
| `targets[].resource_limit` | Bound on records read per target (up to `10000`). The example uses `50`. |
| `targets[].allowed_tags` | Optional allowlist of structural resource tags emitted in plaintext. Defaults to `service.name`, `service.namespace`, `deployment.environment`, `k8s.namespace.name`, `k8s.deployment.name`, and `k8s.cluster.name`. |
| `targets[].tag_value_names` | Optional subset of allowlisted tags whose values get read; non-allowlisted names are ignored. When omitted, all discovered allowlisted tags are queried. |
| `targets[].max_tag_values_per_tag` | Cap per tag, `20` in the example (up to `1000`), so one busy tag can't eat the whole claim. |
| `targets[].stale_after` | Optional duration threshold for evaluating observation staleness (`stale` warning and freshness state when exceeded). |
| `targets[].enabled` | Disabled targets aren't served. |
| `targets[].declared_ids` | IDs you declare elsewhere, used as declared-vs-observed comparison hints for core. |
| `targets[].observed_only_hint` | Companion hint for that same core-owned comparison. |
| `targets[].freshness_probe_enabled` | Also call `GET /api/echo` and emit a `freshness_probe` trace signal alongside the tag reads. |
| `targets[].service_graph_enabled` | Query Tempo TraceQL metrics (`/api/metrics/query` with `/api/metrics/query_range` fallback) to emit `observability.service_graph_edge` facts, degrading cleanly with an `unsupported` warning when disabled/unsupported. |
| `targets[].lookback` | The tag-search and service-graph aggregation window. The example uses `1h`. |

## Limits settings

Mind the casing in this repo, because it trips people up. The `limits` keys are camelCase here.

| Setting | How it behaves |
| --- | --- |
| `limits.maxResultBytes` | Above this many encoded bytes the claim fails terminal with `result_too_large`. The example sets `3145728`, the default is `3500000`, and the ceiling is 64 MiB. Keep `process.stdout_limit_bytes` above it. |
| `limits.maxRecordsPerClaim` | Accepted so the host envelope parses. The host enforces it, not this collector. |
| `limits.maxPayloadBytes` | Same story: parsed here, enforced by the host. |
| `limits.claimTimeoutSeconds` | Same story again. It documents the budget the host applies. |

Unknown config fields fail closed as terminal `invalid_config` before any provider contact. A claim for a scope you haven't configured fails retryable with no facts.

## Credentials

Secrets travel by environment-variable name only. `token_env` and `tenant_id_env` name variables the collector process reads at claim time. A named variable that resolves to nothing fails closed at config parse, before any provider contact.

The collector supports exactly these credentials:

| Setting | Header sent | When to use it |
| --- | --- | --- |
| `token_env` | `Authorization: Bearer <token>` | A Tempo (or proxy) that requires a bearer token. Leave empty for an unauthenticated Tempo; no `Authorization` header is sent. |
| `tenant_id` / `tenant_id_env` | `X-Scope-OrgID: <tenant>` | A multi-tenant Tempo. `tenant_id_env` wins over `tenant_id` when both are set. Leave both empty for a single-tenant Tempo. |

There is no basic-auth, API-key, or custom-header setting, and credentials never appear in query parameters, facts, logs, or statuses. The tenant value is recorded in facts only as a presence flag and a fingerprint.

Give the token read-only access only. The collector needs `GET` on `/api/v2/search/tags` and `/api/v2/search/tag/{tag}/values`, plus `/api/echo` when `freshness_probe_enabled` is set and `/api/metrics/query` (or `/api/metrics/query_range`) when `service_graph_enabled` is set. Nothing it does writes to Tempo. On Grafana Cloud, issue an Access Policy token with the `traces:read` scope, point `token_env` at it, and set the tenant to your stack's tenant ID. That scope is the minimum, but the direct Grafana Cloud Tempo endpoints (`tempo-prod-*.grafana.net`) expect HTTP Basic Auth (`<instance_id>:<token>`), not a bare bearer token, so sending `Authorization: Bearer` straight to them returns `401` (surfaced as `permission_hidden`). Put an auth-terminating gateway or proxy that accepts bearer tokens in front of this bearer-only collector for Grafana Cloud targets.

## Authorization

There are no authorization settings in the activation file. The host checks permission to emit each fact kind when it accepts a result, so you will not find permission or grant keys here.
