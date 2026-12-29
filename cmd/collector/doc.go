// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Command collector is the Eshu Tempo trace-signal collector entrypoint. With
// no arguments (or --sdk-stdio) it serves one claim: it reads one
// collector-sdk/v1alpha1 request from stdin, bootstraps OpenTelemetry via
// github.com/eshu-hq/eshu-sdk/otel (in-process eshu_dp_tempo_* metrics relayed
// in Result.Telemetry, bounded OTLP spans correlated to W3C traceparent, and
// canonical telemetrycontract JSON logs on stderr), and writes one pure JSON
// result to stdout. With the seed subcommand it writes its own binary and
// manifest into a directory so an init container can install the component
// without a shell.
package main
