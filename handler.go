// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/transport"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/eshu-hq/eshu-collector-tempo/tempo"
)

// Handler runs one claim. The zero value is usable: it reads the process
// environment, the wall clock, and the production Tempo HTTP client.
type Handler struct {
	// Getenv resolves credential environment variables; nil selects an
	// empty environment so missing credentials fail closed.
	Getenv func(string) string
	// Now supplies the clock; nil selects time.Now.
	Now func() time.Time
	// ClientFactory builds provider clients; nil selects the production
	// Tempo HTTP client so tests drive the source without a network.
	ClientFactory tempo.ClientFactory
	// Metrics records Tempo collector telemetry signals; nil uses Meter when
	// set, or discards metrics otherwise.
	Metrics tempo.MetricsRecorder
	// Meter builds an OpenTelemetry MetricsRecorder when Metrics is nil.
	Meter metric.Meter
	// Tracer emits bounded tempo.observe and tempo.fetch spans; nil disables
	// tracing.
	Tracer trace.Tracer
	// Logger receives one canonical telemetrycontract JSON record per claim
	// (both success and failure). When nil and Log is set, a canonical
	// telemetrycontract logger writing to Log is constructed automatically.
	Logger *slog.Logger
	// Log is a fallback io.Writer for canonical JSON claim records when
	// Logger is nil; nil disables logging.
	Log io.Writer
}

func (h Handler) now() time.Time {
	if h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h Handler) getenv(key string) string {
	if h.Getenv != nil {
		return h.Getenv(key)
	}
	return ""
}

func (h Handler) metricsRecorder(ctx context.Context, logger *slog.Logger) tempo.MetricsRecorder {
	if h.Metrics != nil {
		return h.Metrics
	}
	if h.Meter != nil {
		recorder, err := tempo.NewOTelMetrics(h.Meter)
		if err == nil {
			return recorder
		}
		if logger != nil {
			logger.WarnContext(ctx, "initialize OpenTelemetry metrics failed; discarding metrics",
				telemetrycontract.EventAttr("collector.metrics_init_failed"),
				slog.String(telemetrycontract.LogKeyCollectorKind, CollectorKind),
				slog.String("error", err.Error()),
			)
		}
	}
	return tempo.DiscardMetrics()
}

func (h Handler) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	if h.Log == nil {
		return nil
	}
	b, err := telemetrycontract.NewBootstrap(ServiceName)
	if err != nil {
		return nil
	}
	return telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", h.Log)
}

// Handle collects the Tempo target named by the claim and returns the SDK
// result the host validates and commits. It never returns facts together
// with a failure state, never lets a credential into a result, and echoes
// the claim unchanged so the host's identity check passes. A bad activation
// fails closed as terminal invalid_config before any provider contact.
// Authorization is host-enforced at emission; the satellite carries no grant
// material.
func (h Handler) Handle(ctx context.Context, request Request) sdk.Result {
	started := h.now()
	claim := request.Claim
	logger := h.logger()

	finish := func(result sdk.Result, class, operation string) sdk.Result {
		LogClaim(ctx, logger, claim, result, h.now().Sub(started), class, operation)
		return result
	}

	parsed, err := parseSettings(request.Config, h.getenv)
	if err != nil {
		return finish(terminalResult(claim, started, h.now().Sub(started), FailureInvalidConfig), FailureInvalidConfig, "")
	}
	source, err := tempo.NewClaimedSource(tempo.SourceConfig{
		CollectorInstanceID: claim.InstanceID,
		Targets:             parsed.targets,
		ClientFactory:       h.ClientFactory,
		Now:                 h.Now,
		Metrics:             h.metricsRecorder(ctx, logger),
		Tracer:              h.Tracer,
	})
	if err != nil {
		return finish(terminalResult(claim, started, h.now().Sub(started), FailureInvalidConfig), FailureInvalidConfig, "")
	}
	result, err := source.Collect(ctx, claim)
	if err == nil {
		encoded, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			return finish(terminalResult(claim, started, h.now().Sub(started), FailureInvalidEvidence), FailureInvalidEvidence, "")
		}
		if len(encoded) > parsed.maxResultBytes {
			return finish(terminalResult(claim, started, h.now().Sub(started), FailureResultTooLarge), FailureResultTooLarge, "")
		}
		return finish(result, "", "")
	}
	var providerFailure transport.ProviderFailure
	if errors.As(err, &providerFailure) {
		return finish(
			providerResult(claim, started, h.now().Sub(started), providerFailure),
			providerFailure.FailureClass(),
			providerFailure.FailureOperation(),
		)
	}
	if isDeadlineExceeded(err) {
		return finish(failureResult(claim, started, h.now().Sub(started), FailureClaimDeadline, false, 0), FailureClaimDeadline, "")
	}
	return finish(terminalResult(claim, started, h.now().Sub(started), FailureInvalidEvidence), FailureInvalidEvidence, "")
}

// LogClaim writes one canonical telemetrycontract JSON record describing the
// completed claim (both success and failure). It carries claim identity,
// bounded counts, and bounded failure vocabulary only: never a credential,
// tenant ID, target URL, TraceQL query, or provider response body.
func LogClaim(
	ctx context.Context,
	logger *slog.Logger,
	claim sdk.Claim,
	result sdk.Result,
	duration time.Duration,
	failureClass string,
	operation string,
) {
	if logger == nil {
		return
	}
	if duration < 0 {
		duration = 0
	}
	attrs := []any{
		telemetrycontract.EventAttr("collector.claim_completed"),
		telemetrycontract.PhaseAttr(telemetrycontract.PhaseEmission),
		slog.String(telemetrycontract.LogKeyCollectorKind, CollectorKind),
		slog.String("component_id", claim.ComponentID),
		slog.String("instance_id", claim.InstanceID),
		slog.String(telemetrycontract.LogKeyScopeID, claim.Scope.ID),
		slog.String("work_item_id", claim.WorkItemID),
		slog.String("state", string(result.State)),
		slog.Int("fact_count", len(result.Facts)),
		slog.Int("warning_count", statusWarningCount(result.Statuses)),
		slog.Int64("duration_ms", duration.Milliseconds()),
	}
	if result.Generation.FreshnessHint != "" {
		attrs = append(attrs, slog.String("freshness_hint", result.Generation.FreshnessHint))
	}
	if failureClass != "" {
		attrs = append(attrs, telemetrycontract.FailureClassAttr(failureClass))
	}
	if operation != "" {
		attrs = append(attrs, slog.String("operation", operation))
	}
	if failureClass != "" {
		logger.WarnContext(ctx, "collector claim completed", attrs...)
		return
	}
	logger.InfoContext(ctx, "collector claim completed", attrs...)
}

func statusWarningCount(statuses []sdk.Status) int {
	total := 0
	for _, status := range statuses {
		total += status.WarningCount
	}
	return total
}
