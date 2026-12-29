// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkseed "github.com/eshu-hq/eshu-sdk/collector/seed"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	collector "github.com/eshu-hq/eshu-collector-tempo"
	"github.com/eshu-hq/eshu-collector-tempo/tempo"
)

type claimOptions struct {
	disableGlobalProviders bool
	spanProcessor          sdktrace.SpanProcessor
	shutdownTimeout        time.Duration
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, time.Now, nil); err != nil {
		if len(os.Args) > 1 && os.Args[1] == "seed" {
			fmt.Fprintf(os.Stderr, "collector: %v\n", err)
		}
		os.Exit(1)
	}
}

// run dispatches on the first argument: "seed" installs the binary and
// manifest, anything else serves one claim.
func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	now func() time.Time,
	factory tempo.ClientFactory,
) error {
	return runWithOptions(ctx, args, stdin, stdout, stderr, getenv, now, factory, claimOptions{})
}

func runWithOptions(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	now func() time.Time,
	factory tempo.ClientFactory,
	opts claimOptions,
) error {
	if len(args) > 0 && args[0] == "seed" {
		return runSeed(args[1:], stdout, getenv)
	}
	return runClaim(ctx, args, stdin, stdout, stderr, getenv, now, factory, opts)
}

// runSeed implements `collector seed --dest DIR [--image-ref REF@sha256:DIGEST]`
// through the shared SDK seed command: it installs this binary (0755) and the
// embedded manifest (0644) idempotently, stamping --image-ref or
// COLLECTOR_IMAGE_REF into the manifest's artifact image. Failures wrap the
// SDK's ErrUsage, ErrInvalidImageRef, and ErrManifestImage sentinels.
func runSeed(args []string, stdout io.Writer, getenv func(string) string) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("seed: resolve own executable: %w", err)
	}
	return sdkseed.Run(args, stdout, getenv, executable, collector.ManifestYAML)
}

func runClaim(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	now func() time.Time,
	factory tempo.ClientFactory,
	opts claimOptions,
) error {
	flags := flag.NewFlagSet("collector", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	// --sdk-stdio is the documented process-adapter argument. Serving one
	// claim from stdin is the only claim mode, so the flag only has to parse.
	flags.Bool("sdk-stdio", true, "read one collector SDK host request from stdin")
	if err := flags.Parse(args); err != nil {
		logBootstrapError(ctx, stderr, "collector.invalid_args", "invalid collector arguments", err)
		return err
	}
	if flags.NArg() > 0 {
		err := fmt.Errorf("unexpected argument %q", flags.Arg(0))
		logBootstrapError(ctx, stderr, "collector.invalid_args", "invalid collector arguments", err)
		return err
	}
	request, err := collector.ParseRequest(stdin)
	if err != nil {
		logBootstrapError(ctx, stderr, "collector.parse_request_failed", "parse SDK request failed", err)
		return err
	}

	signalCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	tracedCtx, rt, err := sdkotel.BootstrapCollector(signalCtx, sdkotel.CollectorConfig{
		ServiceName:            collector.ServiceName,
		ServiceVersion:         collector.Version,
		Component:              "collector",
		RuntimeRole:            "collector",
		LogWriter:              stderr,
		ShutdownTimeout:        opts.shutdownTimeout,
		DisableGlobalProviders: opts.disableGlobalProviders,
	}, request.SDKRequest())
	if err != nil {
		logBootstrapError(signalCtx, stderr, "collector.telemetry_bootstrap_failed", "bootstrap collector telemetry failed", err)
		return err
	}
	defer func() { _ = rt.Shutdown(context.WithoutCancel(tracedCtx)) }()
	if opts.spanProcessor != nil {
		rt.TracerProvider.RegisterSpanProcessor(opts.spanProcessor)
	}

	tracer := rt.Tracer("")
	claimCtx, claimSpan := tracer.Start(tracedCtx, telemetrycontract.SpanCollectorClaimedRun, trace.WithAttributes(
		attribute.String(telemetrycontract.MetricDimensionCollectorKind, collector.CollectorKind),
		attribute.String(telemetrycontract.MetricDimensionSourceSystem, collector.SourceSystem),
	))

	// The claim deadline is the initial lease expiry. The collector stops
	// early with a retryable result of its own instead of being killed
	// mid-request: it stops starting provider calls at the deadline minus
	// min(2s, 5% of the time left).
	runCtx, cancel, ok := claimContext(claimCtx, now(), request.Claim.Deadline)
	defer cancel()

	var result sdk.Result
	if !ok {
		result = collector.DeadlineExceededResult(request.Claim, now())
		collector.LogClaim(claimCtx, rt.Logger, request.Claim, result, 0, collector.FailureClaimDeadline, "")
	} else {
		handler := collector.Handler{
			Getenv:        getenv,
			Now:           now,
			ClientFactory: factory,
			Meter:         rt.Meter(""),
			Tracer:        tracer,
			Logger:        rt.Logger,
		}
		result = handler.Handle(runCtx, request)
	}

	telemetryCtx := context.WithoutCancel(claimCtx)
	maxResultBytes := collector.EffectiveMaxResultBytes(request.Config)

	tel, telErr := rt.CollectTelemetry(telemetryCtx)
	if telErr != nil {
		rt.Logger.WarnContext(telemetryCtx, "collect telemetry delta failed",
			telemetrycontract.EventAttr("collector.telemetry_collect_failed"),
			slog.String("error", telErr.Error()),
		)
	} else if tel != nil {
		attachTelemetryWithinBudget(telemetryCtx, rt.Logger, &result, tel, maxResultBytes)
	}

	claimSpan.SetAttributes(
		attribute.String("state", string(result.State)),
		attribute.Int("fact_count", len(result.Facts)),
		attribute.Int("warning_count", resultWarningCount(result)),
	)
	if fc := resultFailureClass(result); fc != "" {
		claimSpan.SetAttributes(attribute.String("failure_class", fc))
		claimSpan.SetStatus(codes.Error, fc)
	} else {
		claimSpan.SetStatus(codes.Ok, "")
	}
	claimSpan.End()
	_ = rt.Shutdown(telemetryCtx)

	if err := writeResult(stdout, result); err != nil {
		rt.Logger.ErrorContext(telemetryCtx, "write collector result failed",
			telemetrycontract.EventAttr("collector.result_write_failed"),
			slog.String("error", err.Error()),
		)
		return err
	}
	return nil
}

func attachTelemetryWithinBudget(
	ctx context.Context,
	logger *slog.Logger,
	result *sdk.Result,
	tel *sdk.Telemetry,
	maxResultBytes int,
) {
	result.Telemetry = tel
	encoded, err := json.Marshal(result)
	if err == nil && len(encoded) <= maxResultBytes {
		return
	}
	result.Telemetry = nil
	if logger != nil {
		logger.WarnContext(ctx, "telemetry dropped to stay within maxResultBytes",
			telemetrycontract.EventAttr("collector.telemetry_dropped_over_budget"),
			slog.String(telemetrycontract.LogKeyCollectorKind, collector.CollectorKind),
			slog.Int("encoded_bytes", len(encoded)),
			slog.Int("max_result_bytes", maxResultBytes),
			slog.Int("counter_count", len(tel.Counters)),
			slog.Int("histogram_count", len(tel.Histograms)),
		)
	}
}

func resultFailureClass(result sdk.Result) string {
	for _, status := range result.Statuses {
		if status.Class == sdk.StatusFailure {
			return status.FailureClass
		}
	}
	return ""
}

func resultWarningCount(result sdk.Result) int {
	total := 0
	for _, status := range result.Statuses {
		total += status.WarningCount
	}
	return total
}

func logBootstrapError(ctx context.Context, stderr io.Writer, event, msg string, err error) {
	if stderr == nil {
		return
	}
	b, bErr := telemetrycontract.NewBootstrap(collector.ServiceName)
	if bErr != nil {
		return
	}
	tracedCtx := sdkotel.ExtractTraceContextFromEnv(ctx)
	logger := telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", stderr)
	logger.ErrorContext(tracedCtx, msg,
		telemetrycontract.EventAttr(event),
		slog.String(telemetrycontract.LogKeyCollectorKind, collector.CollectorKind),
		slog.String("error", err.Error()),
	)
}

// claimContext bounds one claim by its deadline minus a safety margin. It
// reports false when no deadline is left; the caller then fails the claim
// retryable without provider contact.
func claimContext(ctx context.Context, now time.Time, deadline time.Time) (context.Context, context.CancelFunc, bool) {
	if deadline.IsZero() {
		return ctx, func() {}, true
	}
	remaining := deadline.Sub(now)
	if remaining <= 0 {
		return ctx, func() {}, false
	}
	margin := remaining / 20
	if margin > 2*time.Second {
		margin = 2 * time.Second
	}
	if margin >= remaining {
		return ctx, func() {}, false
	}
	bounded, cancel := context.WithTimeout(ctx, remaining-margin)
	return bounded, cancel, true
}

func writeResult(stdout io.Writer, result any) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return errors.New("encode result")
	}
	if _, err := stdout.Write(append(encoded, '\n')); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	return nil
}
