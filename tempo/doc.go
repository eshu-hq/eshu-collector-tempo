// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package tempo collects bounded live Tempo metadata as observability
// source facts for the collector-sdk/v1alpha1 wire contract.
//
// The package reads configured Tempo API targets and emits
// observability.source_instance, observability.observed_trace_signal,
// observability.service_graph_edge, and observability.coverage_warning
// facts. Plaintext tag values are strictly limited to allowlisted
// structural resource tags; it never fetches or persists raw trace
// spans, trace retrieval payloads, raw trace IDs, arbitrary attributes,
// tenant IDs, tenant headers, credentials, or provider response
// bodies. Eshu core owns admission, projection, and persistence; this
// package returns one collector result per host claim and the host
// checks permission to emit each kind before accepting it.
//
// Fact payloads use the pinned
// github.com/eshu-hq/eshu-sdk/factschema module. HTTP transport and
// failure classification come from the pinned
// github.com/eshu-hq/eshu-sdk/collector/transport package. Live
// eshu_dp_tempo_* metrics (NewOTelMetrics) and bounded tempo.observe and
// tempo.fetch spans flow through OpenTelemetry interfaces wired by the
// collector entrypoint.
package tempo
