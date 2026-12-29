// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package collector is the SDK adapter for the Tempo trace-signal
// collector. It turns one collector-sdk/v1alpha1 host request into one
// SDK result: it validates the request (including optional W3C trace_context),
// resolves the activation config (targets plus the shared limits stanza)
// against the process environment, runs the tempo producer with live
// eshu_dp_tempo_* OpenTelemetry metrics and bounded tempo.observe/tempo.fetch
// spans, emits canonical telemetrycontract JSON claim records on stderr, and
// maps every outcome — including a bad activation or an unconfigured scope —
// to a result the host validator accepts. The host checks permission to emit
// each fact kind before it accepts a result.
package collector
