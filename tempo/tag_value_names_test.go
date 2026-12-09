// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package tempo

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestTagValueNamesUnscopedSpellingFetchesCanonicalEndpoint pins that an
// operator who copies the unscoped allowlist spelling into tag_value_names
// fetches the scope-qualified endpoint the tag catalog discovered, while an
// explicitly scoped entry keeps the operator's scope.
func TestTagValueNamesUnscopedSpellingFetchesCanonicalEndpoint(t *testing.T) {
	t.Parallel()

	var canonicalHits, unscopedHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "resource", "tags": []string{"service.name", "deployment.environment"}},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			canonicalHits.Add(1)
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "checkout"}},
			})
		case "/api/v2/search/tag/service.name/values":
			unscopedHits.Add(1)
			http.NotFound(w, r)
		case "/api/v2/search/tag/resource.deployment.environment/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "prod"}},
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
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:       "tempo-prod",
		InstanceID:    "tempo-main",
		BaseURL:       server.URL,
		TagValueNames: []string{"service.name", "resource.deployment.environment"},
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if canonicalHits.Load() != 1 || unscopedHits.Load() != 0 {
		t.Fatalf("canonical hits = %d, unscoped hits = %d; want 1 and 0", canonicalHits.Load(), unscopedHits.Load())
	}
	if result.Stats.Partial {
		t.Fatalf("Stats.Partial = true (warnings=%#v), want a complete read", result.Warnings)
	}
	foundService := false
	for _, signal := range result.Signals {
		if signal.ServiceName == "checkout" {
			foundService = true
		}
	}
	if !foundService {
		t.Fatalf("signals = %#v, want a plaintext service.name=checkout signal", result.Signals)
	}
}
