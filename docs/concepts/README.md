# Concepts

## What this is

A pre-release collector that asks a live Tempo target which trace tags exist and what values show up for the few tags you name, then reports the answers to Eshu as facts, with freshness attached. Spans and trace payloads stay in Tempo where they belong.

## Why it exists

Eshu needs live evidence about trace coverage — which services a Tempo target has actually seen lately — without dragging bulky, sensitive traces across the wire.

## The one idea to keep: allowlisted structural metadata only

Allowlisted low-cardinality structural resource tags (`service.name`, `service.namespace`, `deployment.environment`, `k8s.namespace.name`, `k8s.deployment.name`, `k8s.cluster.name`, or an operator-configured `allowed_tags` list) are emitted in plaintext alongside `sha256:`-prefixed fingerprints so services can be searched and correlated. Non-allowlisted tags, raw trace spans, trace IDs, exemplars, tenant IDs, credentials, and arbitrary provider response bodies never cross into a fact.

## Claims and grants

The host hands over one claim (one bounded unit of work) at a time and owns claims, leases, and commits; core owns admission and storage. All four emitted kinds (`observability.source_instance`, `observability.observed_trace_signal`, `observability.service_graph_edge`, `observability.coverage_warning`) are core-owned, so the host enforces a live producer grant at emission — this collector carries no grant material of its own (see [Configuration](../reference/configuration.md)).

## Boundaries

It never writes to Tempo or persists traces, holds no Postgres, graph, queue, or lease handle, and never imports Eshu core internals. There is no rules read here, unlike some siblings: tag and allowlisted tag-value reads run every claim, the `/api/echo` freshness probe runs when enabled, and optional TraceQL metrics queries (`/api/metrics/query` with fallback to `/api/metrics/query_range`) run when `service_graph_enabled` is enabled.
