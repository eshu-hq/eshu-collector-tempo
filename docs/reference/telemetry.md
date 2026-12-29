# Telemetry reference

This collector runs as a short-lived `--sdk-stdio` process invoked once per claim by the Eshu extension host. Because short-lived processes cannot host a long-lived Prometheus scrape endpoint, telemetry uses a hybrid OpenTelemetry model powered by `github.com/eshu-hq/eshu-sdk/otel` (`BootstrapCollector`):

- **Metrics (`Result.Telemetry`)**: in-process OpenTelemetry counters and histograms recorded onto an `sdkmetric.ManualReader` via `rt.Meter`, snapshotted at claim completion, validated by `collector.Telemetry.Validate()`, and attached to `Result.Telemetry` on `stdout` for cumulative host-side replay.
- **Traces (optional OTLP)**: bounded spans (`collector.claimed_run`, `tempo.observe`, `tempo.fetch`) correlated to incoming W3C Trace Context and flushed over OTLP (`grpc` or `http/protobuf`) when `OTEL_EXPORTER_OTLP_ENDPOINT` is configured. Shutdown is bounded (`500ms` default) and non-fatal so an unreachable endpoint never stalls or fails a claim.
- **Logs (`stderr`)**: canonical structured JSON records emitted via `telemetrycontract.NewLogger` (`rt.Logger`) to `stderr` for every claim (both success and failure), keeping `stdout` strictly reserved for a single `collector.Result` JSON document.

## Metrics (`eshu_dp_tempo_*`)

All collector metrics share the manifest-declared prefix `eshu_dp_tempo_` (`manifest.yaml` `spec.telemetry.metricsPrefix`, mirrored by `collector.MetricsPrefix` and `tempo.MetricPrefix`).

| Metric name | Type | Unit | Labels | Description |
| --- | --- | --- | --- | --- |
| `eshu_dp_tempo_provider_requests_total` | `Int64Counter` | `{request}` | `provider`, `status_class` | Total Tempo provider metadata requests by provider and status class (`success`, `retryable`, `rate_limited`, `auth_denied`, `terminal`). |
| `eshu_dp_tempo_fetch_duration_seconds` | `Float64Histogram` | `s` | `provider`, `status_class` | Tempo metadata fetch duration in seconds with explicit bucket boundaries `[0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60]`. |
| `eshu_dp_tempo_facts_emitted_total` | `Int64Counter` | `{fact}` | `provider`, `fact_kind` | Total emitted observability source facts by manifest-owned fact kind. |
| `eshu_dp_tempo_rate_limited_total` | `Int64Counter` | `{event}` | `provider` | Total Tempo provider rate-limited responses (`429`). |
| `eshu_dp_tempo_retries_total` | `Int64Counter` | `{retry}` | `provider` | Total Tempo provider HTTP request retries performed. |
| `eshu_dp_tempo_redactions_total` | `Int64Counter` | `{redaction}` | `provider` | Total metadata-only Tempo redactions applied. |
| `eshu_dp_tempo_high_cardinality_rejected_total` | `Int64Counter` | `{tag}` | `provider` | Total Tempo high-cardinality tag-value reads rejected. |
| `eshu_dp_tempo_stale_total` | `Int64Counter` | `{observation}` | `provider` | Total Tempo metadata observations classified stale. |

Label values belong exclusively to closed, low-cardinality vocabularies: `provider` (`tempo`), `status_class` (bounded failure class or `success`), and `fact_kind` (the four manifest-owned fact kinds). Scope IDs, instance IDs, URLs, tenant IDs, and tag values never appear as metric labels.

## Spans

Each claim emits a bounded three-level span hierarchy with `service.name=eshu-collector-tempo` and `service.namespace=eshu`:

| Span name | Parent | Bounded attributes |
| --- | --- | --- |
| `collector.claimed_run` | Incoming W3C parent (if present) | `collector_kind`, `source_system`, `state`, `fact_count`, `warning_count`, and `failure_class` on error. |
| `tempo.observe` | `collector.claimed_run` | `provider`, `collector_kind`, `state`, `fact_count`, `warning_count`, `partial`, `truncated`, and `failure_class` on error. |
| `tempo.fetch` | `tempo.observe` | `provider`, `pages_fetched`, `signals`, `service_graph_edges`, `warnings`, `retries`, `rate_limits`, `redactions`, `stale`, `high_cardinality_rejected`, `partial`, `truncated`, plus bounded `operation` and `failure_class` on error. |

Error span status descriptions carry only bounded failure classes (for example `retryable`, `rate_limited`, `auth_denied`, `terminal`, `invalid_claim`, `fact_invalid`, `claim_deadline_exceeded`), never raw error messages, provider bodies, TraceQL queries, or URLs.

## Trace context propagation

`BootstrapCollector` extracts W3C Trace Context in priority order:

1. `request.trace_context` (`traceparent` and optional `tracestate`) on the stdin JSON `Request`. Malformed `trace_context` values fail closed at parse time without echoing untrusted input.
2. `TRACEPARENT` and optional `TRACESTATE` process environment variables when `request.trace_context` is absent.

Extracted trace context links `collector.claimed_run`, `tempo.observe`, `tempo.fetch`, and canonical `stderr` log records (`trace_id`, `span_id`) directly to the host's parent span.

## Canonical `stderr` JSON log schema

All operational logs during claim serving write single-line JSON records to `stderr` using `telemetrycontract.NewLogger` (`rt.Logger`), for both successful and failed claims:

| Field | Value / Notes |
| --- | --- |
| `timestamp` | UTC RFC3339Nano timestamp. |
| `severity_text` | `INFO` (successful/partial claim), `WARN` (failed claim or non-fatal telemetry warning), or `ERROR` (argument, parse, bootstrap, or stdout write error). |
| `severity_number` | OTEL severity number (`9`, `13`, `17`) when an active span context exists. |
| `message` | Static human-readable message. |
| `trace_id`, `span_id` | W3C hex IDs injected by `telemetrycontract.TraceHandler` when a span context is active. |
| `service_name` | `eshu-collector-tempo`. |
| `service_namespace` | `eshu`. |
| `component` | `collector`. |
| `runtime_role` | `collector`. |
| `event_name` | Closed event identifier (`collector.claim_completed`, `collector.invalid_args`, `collector.parse_request_failed`, `collector.telemetry_bootstrap_failed`, `collector.metrics_init_failed`, `collector.telemetry_collect_failed`, `collector.telemetry_dropped_over_budget`, `collector.result_write_failed`). |
| `pipeline_phase` | `emission` on `collector.claim_completed` records. |
| `collector_kind` | `tempo`. |
| `component_id`, `instance_id`, `scope_id`, `work_item_id` | Host-supplied claim identity fields on `collector.claim_completed`. |
| `state`, `fact_count`, `warning_count`, `duration_ms` | Bounded outcome summary fields on `collector.claim_completed` (plus optional `freshness_hint`, `failure_class`, `operation`). |

`stdout` is strictly reserved for the single encoded `collector.Result` JSON document; no log record or diagnostic text is ever written to `stdout`.

## Environment variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `TRACEPARENT` | unset | Fallback W3C `traceparent` header when `request.trace_context` is absent. |
| `TRACESTATE` | unset | Optional fallback W3C `tracestate` header used with `TRACEPARENT`. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | unset | OTLP endpoint for span export (no-op when unset). |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | OTLP transport protocol: `grpc` or `http/protobuf`. |
| `OTEL_EXPORTER_OTLP_INSECURE` | `false` | Set `true` to disable TLS for bare `host:port` OTLP endpoints (`http://` endpoints disable TLS automatically). |

## Redaction guarantees

- Bearer tokens (`token_env`), tenant IDs (`tenant_id` / `tenant_id_env`), target base URLs, TraceQL query bodies, raw trace spans, raw trace IDs, provider HTTP response bodies, and non-allowlisted tag values are never recorded in metrics, span attributes, span status messages, or `stderr` logs.
- `collector.Telemetry.Validate()` rejects sensitive label keys, secret-shaped label values, unbounded series counts, and invalid histogram buckets before emission.
- Malformed stdin requests (including invalid `trace_context`) fail closed with redacted error messages that never quote untrusted input.
