# Facts reference

## The facts, all four of them

This list mirrors `manifest.yaml` and its `emittedFacts`. Treat the two as a pair: change one, update the other. Each kind uses schema version `1.0.0` and source confidence `reported`, meaning Tempo reported the value itself.

| Kind | Reading one tells you… | Tempo read behind it |
| --- | --- | --- |
| `observability.source_instance` | this Tempo target is configured | the target from your config |
| `observability.observed_trace_signal` | allowlisted structural resource tags, tag scopes, and freshness probe are live | `GET /api/v2/search/tags`, `GET /api/v2/search/tag/{tag}/values`, optional `GET /api/echo` |
| `observability.service_graph_edge` | runtime service-to-service call edges and rate/error/latency summaries | optional `GET /api/metrics/query` or `GET /api/metrics/query_range` |
| `observability.coverage_warning` | part of the picture is missing, truncated, stale, or degraded | whichever read above hit trouble |

The `/api/echo` probe runs when `freshness_probe_enabled` is set and emits a `freshness_probe` signal. Service-graph TraceQL metrics run when `service_graph_enabled` is set and degrade cleanly with a scoped `unsupported` warning when Tempo does not support metrics queries.

What never crosses into a fact: raw trace spans, trace retrieval payloads (`/api/traces/{id}`, `/api/search`), raw trace IDs, non-allowlisted tag values, user PII, tenant IDs, credentials, URI query secrets/fragments, and provider response bodies.

## SDK pins

Copied from `go.mod`, which wins any disagreement. No `replace` directives.

| Module | Pin |
| --- | --- |
| `github.com/eshu-hq/eshu-sdk/collector` | `v0.6.1-0.20261231032834-2202b6d45a55` |
| `github.com/eshu-hq/eshu-sdk/factschema` | `v0.4.0` |
| `github.com/eshu-hq/eshu-sdk/otel` | `v0.1.0` |
| `github.com/eshu-hq/eshu-sdk/runtimecontract` | `v0.5.0` |
| `go.opentelemetry.io/otel` | `v1.48.0` |
| `gopkg.in/yaml.v3` | `v3.0.1` |

Go `1.26.12`, per `go.mod`. One leftover gap: older notes flagged that the pinned `factschema` line had no per-kind schema-version helper, so the locked `1.0.0` map lives in `tempo/schema.go`. Check that file before you assume the SDK provides one now.

The manifest ([manifest.yaml](../../manifest.yaml)) stays the source of truth for this list. If a fact kind ever changes, the manifest and this page change together.
