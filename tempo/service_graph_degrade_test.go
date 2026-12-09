// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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

func TestDecodePromLabelsEdgeCases(t *testing.T) {
	t.Parallel()

	for _, raw := range []json.RawMessage{
		nil,
		json.RawMessage(`null`),
		json.RawMessage(`{}`),
		json.RawMessage(`""`),
		json.RawMessage(`"{}"`),
		json.RawMessage(`"malformed"`),
		json.RawMessage(`"key="`),
		json.RawMessage(`[1,2,3]`),
	} {
		if got := decodePromLabels(raw); len(got) != 0 {
			t.Fatalf("decodePromLabels(%s) = %#v, want empty", string(raw), got)
		}
	}
	got := decodePromLabels(json.RawMessage(`"{client=\"a,b\", server=\"c\\\"d\", connection_type=http}"`))
	if got["client"] != "a,b" || got["server"] != `c"d` || got["connection_type"] != "http" {
		t.Fatalf("decodePromLabels(escaped+unquoted) = %#v", got)
	}
}

func TestServiceGraphFallbackAndSecondaryQueryDegradation(t *testing.T) {
	t.Parallel()

	t.Run("query 404 then query_range 429 records single rate_limited warning only", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/search/tags":
				writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
			case "/api/v2/search/tag/resource.service.name/values":
				writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "checkout"}}})
			case "/api/metrics/query":
				w.WriteHeader(http.StatusNotFound)
			case "/api/metrics/query_range":
				w.WriteHeader(http.StatusTooManyRequests)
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
			t.Fatalf("CollectObservedMetadata() error = %v", err)
		}
		if !res.Stats.Partial {
			t.Fatal("Stats.Partial = false, want true")
		}
		var sgWarnings []Warning
		for _, w := range res.Warnings {
			if w.ResourceClass == ResourceClassServiceGraphEdge {
				sgWarnings = append(sgWarnings, w)
			}
		}
		if len(sgWarnings) != 1 || sgWarnings[0].Reason != WarningRateLimited {
			t.Fatalf("service_graph warnings = %#v, want single rate_limited warning only", sgWarnings)
		}
	})

	t.Run("query 404 then query_range 501 records single unsupported warning", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/search/tags":
				writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
			case "/api/v2/search/tag/resource.service.name/values":
				writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "checkout"}}})
			case "/api/metrics/query":
				w.WriteHeader(http.StatusNotFound)
			case "/api/metrics/query_range":
				w.WriteHeader(http.StatusNotImplemented)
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
			t.Fatalf("CollectObservedMetadata() error = %v", err)
		}
		if !res.Stats.Partial {
			t.Fatal("Stats.Partial = false, want true")
		}
		var sgWarnings []Warning
		for _, w := range res.Warnings {
			if w.ResourceClass == ResourceClassServiceGraphEdge {
				sgWarnings = append(sgWarnings, w)
			}
		}
		if len(sgWarnings) != 1 || sgWarnings[0].Reason != WarningUnsupported {
			t.Fatalf("service_graph warnings = %#v, want single unsupported warning only", sgWarnings)
		}
	})

	t.Run("query 200 request-rate then 404 error-rate and latency records unsupported and partial", func(t *testing.T) {
		t.Parallel()

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/search/tags":
				writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
			case "/api/v2/search/tag/resource.service.name/values":
				writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": "checkout"}}})
			case "/api/metrics/query":
				q := r.URL.Query().Get("q")
				if strings.Contains(q, "status = error") || strings.Contains(q, "quantile_over_time") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				writeJSON(t, w, map[string]any{
					"series": []map[string]any{{
						"promLabels": map[string]string{"client": "web", "server": "api"},
						"value":      4.0,
					}},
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
			ServiceGraphEnabled: true,
		})
		if err != nil {
			t.Fatalf("CollectObservedMetadata() error = %v", err)
		}
		if len(res.ServiceGraphEdges) != 1 {
			t.Fatalf("ServiceGraphEdges = %d, want 1 request-rate edge preserved", len(res.ServiceGraphEdges))
		}
		if !res.Stats.Partial {
			t.Fatal("Stats.Partial = false, want true when secondary metrics queries return 404")
		}
		if !hasWarningReason(res.Warnings, WarningUnsupported) {
			t.Fatalf("warnings = %#v, want unsupported warning", res.Warnings)
		}
	})
}
