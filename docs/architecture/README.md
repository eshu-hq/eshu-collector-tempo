# Architecture

Traces are bulky and sensitive, so this collector takes the light-touch route. It asks Tempo which tags exist, reads values only for an explicit structural allowlist (`allowed_tags`, defaulting to `service.name`, `service.namespace`, `deployment.environment`, `k8s.namespace.name`, `k8s.deployment.name`, and `k8s.cluster.name`) emitted in plaintext alongside deterministic fingerprints, and optionally queries TraceQL metrics for live service-to-service call edges. You learn the shape of trace coverage and service dependencies without dragging spans across the wire.

## Where it sits

Tempo API, then this collector, then the extension host, then Eshu core. The host hands over one claim, validates whatever comes back, and owns claims, leases, and commits. Core owns admission, projection, and persistence. This collector owns the conversation with Tempo and nothing downstream of it.

## Following one claim through

```mermaid
sequenceDiagram
    participant Host as Extension host
    participant Col as Collector
    participant Proxy as Auth proxy (Grafana Cloud)
    participant Tempo as Tempo API
    Host->>Col: claim + config (stdin)
    Col->>Col: resolve token_env, tenant_id_env (host checks grant at emission)
    Col->>Proxy: Bearer + optional X-Scope-OrgID
    Proxy->>Tempo: GET /api/v2/search/tags (traces:read)
    Proxy->>Tempo: GET /api/v2/search/tag/{tag}/values
    opt freshness_probe_enabled
        Proxy->>Tempo: GET /api/echo
    end
    opt service_graph_enabled
        Proxy->>Tempo: GET /api/metrics/query (fallback query_range)
    end
    Tempo-->>Col: metadata (never /api/traces/{id})
    Col-->>Host: Result on stdout (facts + warnings)
```

Direct Grafana Cloud Tempo endpoints (`tempo-prod-*.grafana.net`) require HTTP Basic Auth (`<instance_id>:<token>`), so place an auth-terminating proxy that accepts Bearer tokens in front of this collector.

In plain steps: a request arrives, config gets checked before any network call, and the claim scope selects a target. The collector reads tag names, then values for discovered tags permitted by `allowed_tags` (optionally narrowed by `tag_value_names`), optionally pings `/api/echo` as a freshness probe when `freshness_probe_enabled` is set, and optionally queries TraceQL metrics (`/api/metrics/query` with `/api/metrics/query_range` fallback) when `service_graph_enabled` is set. Allowlisted structural tag values are emitted in plaintext alongside fingerprints while non-allowlisted tags are never queried, and the result heads back to the host.

The deadline guard keeps this honest. The collector stops starting provider calls `min(2s, 5% of remaining time)` before the host's kill line. A claim that arrives with no time left fails retryable as `claim_deadline_exceeded` without touching Tempo at all.

## The facts, all four of them

This list mirrors `manifest.yaml` and its `emittedFacts`. Treat the two as a pair: change one, update the other. Each kind uses schema version `1.0.0` and source confidence `reported`, meaning Tempo reported the value itself.

| Kind | Reading one tells you… | Tempo read behind it |
| --- | --- | --- |
| `observability.source_instance` | this Tempo target is configured | the target from your config |
| `observability.observed_trace_signal` | allowlisted structural resource tags, tag scopes, and freshness probe are live | `GET /api/v2/search/tags`, `GET /api/v2/search/tag/{tag}/values`, optional `GET /api/echo` |
| `observability.coverage_warning` | part of the picture is missing, truncated, stale, or degraded | whichever read above hit trouble |
| `observability.service_graph_edge` | runtime service-to-service call edges and rate/error/latency summaries | optional `GET /api/metrics/query` or `GET /api/metrics/query_range` |

There's no rules read and no separate truncation kind here, unlike some siblings; truncation and staleness surface as `observability.coverage_warning` facts on a partial result. The `/api/echo` probe runs when `freshness_probe_enabled` is set, and TraceQL service-graph queries run when `service_graph_enabled` is set, degrading cleanly with an `unsupported` warning when Tempo does not support metrics queries. Tag and allowlisted tag-value reads run every time.

What never crosses into a fact: raw trace spans, trace retrieval payloads (`/api/traces/{id}`, `/api/search`), raw trace IDs (including metric exemplars), non-allowlisted tag values, user PII, tenant IDs, credentials, URI query secrets/fragments, and provider response bodies. Allowlisted structural resource tags are emitted in plaintext alongside deterministic fingerprints; tenant identity carries only a presence flag and fingerprint.

## What it won't do for you

It won't write to Tempo or persist traces. It holds no Postgres, graph, queue, or lease handle, and it never imports Eshu core internals, with `boundary_test.go` standing guard. It won't build the durable envelope or commit facts, since that's host work. The host checks permission to emit each fact kind when it accepts a result.
