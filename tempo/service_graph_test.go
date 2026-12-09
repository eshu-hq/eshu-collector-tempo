// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
)

func TestServiceGraphCollectsEdgesFromMetricsQueryAndDecodesCleanly(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "resource", "tags": []string{"service.name"}},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{
					{"type": "string", "value": "api-gateway"},
					{"type": "string", "value": "checkout-api"},
				},
			})
		case "/api/metrics/query":
			q := r.URL.Query().Get("q")
			switch {
			case strings.Contains(q, "status = error"):
				writeJSON(t, w, map[string]any{
					"series": []map[string]any{
						{
							"labels": []map[string]any{
								{"key": "parent.resource.service.name", "value": map[string]any{"stringValue": "api-gateway"}},
								{"key": "resource.service.name", "value": map[string]any{"stringValue": "checkout-api"}},
								{"key": "parent.resource.service.namespace", "value": map[string]any{"stringValue": "prod-edge"}},
								{"key": "resource.service.namespace", "value": map[string]any{"stringValue": "prod-payments"}},
								{"key": "connection_type", "value": "http"},
							},
							"value": 0.25,
						},
					},
				})
			case strings.Contains(q, "quantile_over_time"):
				writeJSON(t, w, map[string]any{
					"series": []map[string]any{
						{
							"labels": []map[string]any{
								{"key": "parent.resource.service.name", "value": map[string]any{"stringValue": "api-gateway"}},
								{"key": "resource.service.name", "value": map[string]any{"stringValue": "checkout-api"}},
								{"key": "parent.resource.service.namespace", "value": map[string]any{"stringValue": "prod-edge"}},
								{"key": "resource.service.namespace", "value": map[string]any{"stringValue": "prod-payments"}},
								{"key": "connection_type", "value": "http"},
							},
							// 42.8ms in nanoseconds
							"value": 42800000.0,
						},
					},
				})
			default:
				writeJSON(t, w, map[string]any{
					"series": []map[string]any{
						{
							"labels": []map[string]any{
								{"key": "parent.resource.service.name", "value": map[string]any{"stringValue": "api-gateway"}},
								{"key": "resource.service.name", "value": map[string]any{"stringValue": "checkout-api"}},
								{"key": "parent.resource.service.namespace", "value": map[string]any{"stringValue": "prod-edge"}},
								{"key": "resource.service.namespace", "value": map[string]any{"stringValue": "prod-payments"}},
								{"key": "connection_type", "value": "http"},
							},
							"value": 10.5,
						},
						{
							// Incomplete series missing server service must be ignored.
							"promLabels": map[string]string{"client": "orphan-client"},
							"value":      5.0,
						},
					},
				})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Targets: []TargetConfig{{
			ScopeID:             "tempo:parity:prod",
			InstanceID:          "tempo-parity",
			BaseURL:             server.URL,
			ResourceLimit:       100,
			Enabled:             true,
			ServiceGraphEnabled: true,
			Lookback:            10 * time.Minute,
		}},
		Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}
	res, err := source.Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if res.State != collector.ResultComplete {
		t.Fatalf("State = %q, want complete", res.State)
	}
	if _, err := collector.NewValidator(grantContract()).ValidateResult(res); err != nil {
		t.Fatalf("ValidateResult() error = %v", err)
	}

	var edgeFacts []collector.Fact
	for _, fact := range res.Facts {
		if fact.Kind == KindServiceGraphEdge {
			edgeFacts = append(edgeFacts, fact)
		}
	}
	if len(edgeFacts) != 1 {
		t.Fatalf("service_graph_edge facts = %d, want 1", len(edgeFacts))
	}
	decoded, err := factschema.DecodeObservabilityServiceGraphEdge(factschema.Envelope{
		FactKind:      edgeFacts[0].Kind,
		SchemaVersion: edgeFacts[0].SchemaVersion,
		Payload:       edgeFacts[0].Payload,
	})
	if err != nil {
		t.Fatalf("DecodeObservabilityServiceGraphEdge() error = %v", err)
	}
	if decoded.ClientService != "api-gateway" || decoded.ServerService != "checkout-api" {
		t.Fatalf("edge services = %s -> %s, want api-gateway -> checkout-api", decoded.ClientService, decoded.ServerService)
	}
	if decoded.ClientNamespace == nil || *decoded.ClientNamespace != "prod-edge" {
		t.Fatalf("ClientNamespace = %v, want prod-edge", decoded.ClientNamespace)
	}
	if decoded.ServerNamespace == nil || *decoded.ServerNamespace != "prod-payments" {
		t.Fatalf("ServerNamespace = %v, want prod-payments", decoded.ServerNamespace)
	}
	if decoded.ConnectionType == nil || *decoded.ConnectionType != "http" {
		t.Fatalf("ConnectionType = %v, want http", decoded.ConnectionType)
	}
	if decoded.RequestRate == nil || *decoded.RequestRate != 10.5 {
		t.Fatalf("RequestRate = %v, want 10.5", decoded.RequestRate)
	}
	if decoded.RequestCount == nil || *decoded.RequestCount != 6300 {
		t.Fatalf("RequestCount = %v, want 6300", decoded.RequestCount)
	}
	if decoded.ErrorRate == nil || *decoded.ErrorRate != 0.25 {
		t.Fatalf("ErrorRate = %v, want 0.25", decoded.ErrorRate)
	}
	if decoded.ErrorCount == nil || *decoded.ErrorCount != 150 {
		t.Fatalf("ErrorCount = %v, want 150", decoded.ErrorCount)
	}
	if decoded.P95LatencyMs == nil || math.Abs(*decoded.P95LatencyMs-42.8) > 1e-6 {
		t.Fatalf("P95LatencyMs = %v, want 42.8", decoded.P95LatencyMs)
	}
	if decoded.WindowSeconds == nil || *decoded.WindowSeconds != 600 {
		t.Fatalf("WindowSeconds = %v, want 600", decoded.WindowSeconds)
	}
}

func TestServiceGraphFallsBackToQueryRangeAndEvaluatesSampleStaleness(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	staleTs := strconv.FormatInt(fixedNow.Add(-2*time.Hour).UnixMilli(), 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "web"}}})
		case "/api/metrics/query":
			http.NotFound(w, r)
		case "/api/metrics/query_range":
			writeJSON(t, w, map[string]any{
				"series": []map[string]any{{
					"promLabels": map[string]string{
						"client": "web",
						"server": "api",
					},
					"samples": []map[string]any{
						{"timestampMs": staleTs, "value": 2.0},
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Client:  server.Client(),
		Now:     func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	res, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:             "tempo-prod",
		InstanceID:          "tempo-main",
		BaseURL:             server.URL,
		ServiceGraphEnabled: true,
		StaleAfter:          30 * time.Minute,
		Lookback:            time.Hour,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if len(res.ServiceGraphEdges) != 1 {
		t.Fatalf("ServiceGraphEdges = %d, want 1 from /api/metrics/query_range fallback", len(res.ServiceGraphEdges))
	}
	if res.Stats.Stale == 0 || !res.Stats.Partial {
		t.Fatalf("stats = %+v, want Stale > 0 and Partial = true for stale query_range samples", res.Stats)
	}
	if !hasWarningReason(res.Warnings, WarningStale) {
		t.Fatalf("warnings = %#v, want stale warning", res.Warnings)
	}
}

func TestServiceGraphDegradesCleanlyWhenUnsupported(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		statusCode   int
		wantReason   string
		wantMaxCalls int
	}{
		{"404 unsupported", http.StatusNotFound, WarningUnsupported, 2},
		{"501 not implemented no retry", http.StatusNotImplemented, WarningUnsupported, 1},
		{"400 bad request unsupported", http.StatusBadRequest, WarningUnsupported, 1},
		{"403 permission hidden", http.StatusForbidden, WarningPermissionHidden, 1},
		{"429 rate limited", http.StatusTooManyRequests, WarningRateLimited, maxHTTPRetries + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			metricsCalls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/search/tags":
					writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
				case "/api/v2/search/tag/resource.service.name/values":
					writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "checkout"}}})
				case "/api/metrics/query", "/api/metrics/query_range":
					metricsCalls++
					w.WriteHeader(tc.statusCode)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
			if err != nil {
				t.Fatalf("NewHTTPClient() error = %v", err)
			}
			res, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
				ScopeID:             "tempo-prod",
				InstanceID:          "tempo-main",
				BaseURL:             server.URL,
				ServiceGraphEnabled: true,
			})
			if err != nil {
				t.Fatalf("CollectObservedMetadata() error = %v, want clean degradation", err)
			}
			if !res.Stats.Partial {
				t.Fatal("Stats.Partial = false, want true on degraded metrics endpoint")
			}
			if len(res.ServiceGraphEdges) != 0 {
				t.Fatalf("ServiceGraphEdges = %d, want 0", len(res.ServiceGraphEdges))
			}
			if len(res.Signals) != 2 {
				t.Fatalf("tag signals = %d, want 2 preserved despite degraded metrics endpoint", len(res.Signals))
			}
			if metricsCalls > tc.wantMaxCalls {
				t.Fatalf("metricsCalls = %d, want <= %d", metricsCalls, tc.wantMaxCalls)
			}
			var matched int
			for _, w := range res.Warnings {
				if w.ResourceClass == ResourceClassServiceGraphEdge && w.Reason == tc.wantReason {
					matched++
				}
			}
			if matched != 1 {
				t.Fatalf("warnings = %#v, want exactly 1 scoped %q warning", res.Warnings, tc.wantReason)
			}
		})
	}
}

func TestServiceGraphTruncatesAtResourceLimit(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "svc-a"}}})
		case "/api/metrics/query":
			writeJSON(t, w, map[string]any{
				"series": []map[string]any{
					{"promLabels": map[string]string{"client": "a", "server": "b"}, "value": 1.0},
					{"promLabels": map[string]string{"client": "a", "server": "c"}, "value": 2.0},
					{"promLabels": map[string]string{"client": "b", "server": "c"}, "value": 3.0},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	res, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:             "tempo-prod",
		InstanceID:          "tempo-main",
		BaseURL:             server.URL,
		ResourceLimit:       2,
		ServiceGraphEnabled: true,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if len(res.ServiceGraphEdges) != 2 {
		t.Fatalf("ServiceGraphEdges = %d, want capped at 2", len(res.ServiceGraphEdges))
	}
	if !res.Stats.Truncated || !res.Stats.Partial {
		t.Fatalf("stats = %+v, want Truncated=true and Partial=true", res.Stats)
	}
	if !hasWarningReason(res.Warnings, WarningTruncated) {
		t.Fatalf("warnings = %#v, want truncated warning", res.Warnings)
	}
}

func TestServiceGraphEnvelopeNeverEmitsInvalidNumbersAndFailsClosedOnBlankServices(t *testing.T) {
	t.Parallel()

	ctx := extractionPrepContext()

	if _, err := NewServiceGraphEdgeEnvelope(ctx, ServiceGraphEdge{ServerService: "api"}); err == nil {
		t.Fatal("blank client_service = nil error, want error")
	}
	if _, err := NewServiceGraphEdgeEnvelope(ctx, ServiceGraphEdge{ClientService: "web"}); err == nil {
		t.Fatal("blank server_service = nil error, want error")
	}
	badCtx := ctx
	badCtx.ScopeID = ""
	if _, err := NewServiceGraphEdgeEnvelope(badCtx, ServiceGraphEdge{ClientService: "web", ServerService: "api"}); err == nil {
		t.Fatal("blank scope_id = nil error, want error")
	}

	nanVal := math.NaN()
	infVal := math.Inf(1)
	negFloat := -5.0
	negCount := int64(-10)
	fact, err := NewServiceGraphEdgeEnvelope(ctx, ServiceGraphEdge{
		ClientService: "web",
		ServerService: "api",
		RequestRate:   &nanVal,
		ErrorRate:     &infVal,
		P95LatencyMs:  &negFloat,
		RequestCount:  &negCount,
		ErrorCount:    &negCount,
		WindowSeconds: 0,
	})
	if err != nil {
		t.Fatalf("NewServiceGraphEdgeEnvelope() error = %v, want invalid numerics omitted cleanly", err)
	}
	if _, err := json.Marshal(fact); err != nil {
		t.Fatalf("json.Marshal(edge) error = %v, want valid JSON without NaN/Inf", err)
	}
	decoded, err := factschema.DecodeObservabilityServiceGraphEdge(factschema.Envelope{
		FactKind:      fact.Kind,
		SchemaVersion: fact.SchemaVersion,
		Payload:       fact.Payload,
	})
	if err != nil {
		t.Fatalf("DecodeObservabilityServiceGraphEdge() error = %v", err)
	}
	if decoded.RequestRate != nil || decoded.ErrorRate != nil || decoded.P95LatencyMs != nil ||
		decoded.RequestCount != nil || decoded.ErrorCount != nil || decoded.WindowSeconds != nil {
		t.Fatalf("decoded invalid numerics should all be nil, got %#v", decoded)
	}
}
