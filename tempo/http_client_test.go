// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

func TestHTTPClientCollectsBoundedTempoMetadata(t *testing.T) {
	t.Parallel()

	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.String())
		if got := r.Header.Get("X-Scope-OrgID"); got != "tenant-secret-prod" {
			t.Fatalf("tenant header = %q, want configured tenant", got)
		}
		switch r.URL.Path {
		case "/api/echo":
			_, _ = w.Write([]byte("echo"))
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "resource", "tags": []string{"service.name", "deployment.environment", "service.name"}},
					{"name": "span", "tags": []string{"http.method"}},
				},
				"metrics": map[string]any{"inspectedBytes": "12345"},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{
					{"type": "string", "value": "checkout-prod"},
					{"type": "string", "value": "billing-prod"},
					{"type": "string", "value": "checkout-prod"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}
	before := time.Now().UTC()
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:              "tempo-prod",
		InstanceID:           "tempo-main",
		BaseURL:              server.URL,
		TenantID:             "tenant-secret-prod",
		ResourceLimit:        10,
		TagValueNames:        []string{"resource.service.name"},
		MaxTagValuesPerTag:   5,
		ObservedOnlyHint:     true,
		DeclaredIDs:          map[string]struct{}{},
		FreshnessProbeEnable: true,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil", err)
	}

	if !result.Source.TenantPresent || result.Source.TenantFingerprint == "" || !result.Source.TenantRedacted {
		t.Fatalf("tenant metadata = %#v, want redacted tenant presence and fingerprint", result.Source)
	}
	if result.Source.TenantFingerprint == "tenant-secret-prod" {
		t.Fatal("tenant fingerprint leaked raw tenant")
	}
	if len(result.Signals) != 4 {
		t.Fatalf("len(Signals) = %d, want freshness probe, 2 scoped tag sets, and tag-value signal", len(result.Signals))
	}
	if result.Signals[0].SignalKind != SignalKindFreshnessProbe {
		t.Fatalf("Signals[0].SignalKind = %q, want %q", result.Signals[0].SignalKind, SignalKindFreshnessProbe)
	}
	if result.Signals[1].TagScope != "resource" || !slices.Equal(result.Signals[1].TagKeys, []string{"deployment.environment", "service.name"}) {
		t.Fatalf("resource tag set = %#v", result.Signals[1])
	}
	if result.Signals[2].TagScope != "span" || !slices.Equal(result.Signals[2].TagKeys, []string{"http.method"}) {
		t.Fatalf("span tag set = %#v", result.Signals[2])
	}
	tagValSignal := result.Signals[3]
	if got := tagValSignal.TagValueCount; got != 2 {
		t.Fatalf("service tag value count = %d, want duplicate values deduped to 2", got)
	}
	if got := len(tagValSignal.TagValueHashes); got != 2 {
		t.Fatalf("tag value hashes = %d, want 2", got)
	}
	if len(tagValSignal.DiscoveredTagValues) != 1 ||
		tagValSignal.DiscoveredTagValues[0].Name != "service.name" ||
		!slices.Equal(tagValSignal.DiscoveredTagValues[0].Values, []string{"billing-prod", "checkout-prod"}) {
		t.Fatalf("DiscoveredTagValues = %#v, want allowlisted plaintext service.name values", tagValSignal.DiscoveredTagValues)
	}
	for _, signal := range result.Signals {
		if signal.ManuallyCreated != true {
			t.Fatalf("signal %#v should be a manual provider drift candidate", signal)
		}
	}
	if result.Stats.PagesFetched != 3 {
		t.Fatalf("PagesFetched = %d, want echo/tags/tag-values", result.Stats.PagesFetched)
	}
	assertRequestWindowIsRecent(t, requests, before)
	assertNoRawQueryParam(t, requests, "q")
	assertPayloadOmitsString(t, map[string]any{"result": result}, "tenant-secret-prod")
}

func TestHTTPClientRejectsHighCardinalityTagValues(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}}})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{
				{"type": "string", "value": "one"},
				{"type": "string", "value": "two"},
				{"type": "string", "value": "three"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:            "tempo-prod",
		InstanceID:         "tempo-main",
		BaseURL:            server.URL,
		TagValueNames:      []string{"resource.service.name"},
		MaxTagValuesPerTag: 2,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil", err)
	}

	if got := result.Stats.HighCardinalityRejected; got != 1 {
		t.Fatalf("HighCardinalityRejected = %d, want 1", got)
	}
	if len(result.Signals) != 2 {
		t.Fatalf("len(Signals) = %d, want tag-set and tag-value signal", len(result.Signals))
	}
	if got := len(result.Signals[1].TagValueHashes); got != 0 {
		t.Fatalf("tag hashes = %d, want none for high-cardinality values", got)
	}
	if got := len(result.Signals[1].DiscoveredTagValues); got != 0 {
		t.Fatalf("DiscoveredTagValues = %#v, want none for high-cardinality values", result.Signals[1].DiscoveredTagValues)
	}
	if !result.Stats.Partial || !result.Stats.Truncated {
		t.Fatalf("stats = %+v, want Partial=true and Truncated=true on high-cardinality rejection", result.Stats)
	}
	if len(result.Warnings) != 2 || result.Warnings[0].Reason != WarningHighCardinality || result.Warnings[1].Reason != WarningTruncated {
		t.Fatalf("warnings = %#v, want high-cardinality and truncated warnings", result.Warnings)
	}
}

func TestHTTPClientDeduplicatesRepeatedTagScopeResponses(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"scopes": []map[string]any{
				{"name": "resource", "tags": []string{"service.name", "service.name"}},
				{"name": "resource", "tags": []string{"service.name"}},
			},
		})
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:    "tempo-prod",
		InstanceID: "tempo-main",
		BaseURL:    server.URL,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want nil", err)
	}
	if len(result.Signals) != 1 {
		t.Fatalf("len(Signals) = %d, want duplicate tag set collapsed", len(result.Signals))
	}
	if got := result.Signals[0].TagKeys; !slices.Equal(got, []string{"service.name"}) {
		t.Fatalf("TagKeys = %#v, want one service.name", got)
	}
}

func TestHTTPClientReturnsPartialResultAfterRateLimitRetries(t *testing.T) {
	t.Parallel()

	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		http.Error(w, "rate limited tenant-secret-prod", http.StatusTooManyRequests)
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:    "tempo-prod",
		InstanceID: "tempo-main",
		BaseURL:    server.URL,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want partial result on HTTP 429", err)
	}
	if !result.Stats.Partial {
		t.Fatal("Partial = false, want true after HTTP 429")
	}
	if attempts != maxHTTPRetries+1 {
		t.Fatalf("attempts = %d, want %d", attempts, maxHTTPRetries+1)
	}
	if result.Stats.RateLimits != maxHTTPRetries+1 {
		t.Fatalf("RateLimits = %d, want attempts counted", result.Stats.RateLimits)
	}
	if result.Stats.Retries != maxHTTPRetries {
		t.Fatalf("Retries = %d, want %d", result.Stats.Retries, maxHTTPRetries)
	}
	if len(result.Warnings) != 1 || result.Warnings[0].Reason != WarningRateLimited {
		t.Fatalf("warnings = %#v, want one rate_limited warning", result.Warnings)
	}
	assertPayloadOmitsString(t, result, "tenant-secret-prod")
}

func TestHTTPClientDegradesPermissionHiddenTags(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:    "tempo-prod",
		InstanceID: "tempo-main",
		BaseURL:    server.URL,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v, want degrade not fatal", err)
	}
	if len(result.Signals) != 0 {
		t.Fatalf("len(Signals) = %d, want none after denied tags endpoint", len(result.Signals))
	}
	if len(result.Warnings) != 1 || result.Warnings[0].Reason != WarningPermissionHidden {
		t.Fatalf("warnings = %#v, want one permission_hidden warning", result.Warnings)
	}
	if !result.Stats.Partial {
		t.Fatal("Partial = false, want partial after denied endpoint")
	}
}

func TestHTTPClientReturnsTransportHTTPErrorForServerFailure(t *testing.T) {
	t.Parallel()

	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if r.URL.Path != "/api/v2/search/tags" {
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("tempo response body token-secret"))
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v, want nil", err)
	}
	result, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:    "tempo-prod",
		InstanceID: "tempo-main",
		BaseURL:    server.URL,
	})
	if err == nil {
		t.Fatal("CollectObservedMetadata() error = nil, want server failure")
	}
	var httpErr transport.HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("CollectObservedMetadata() error = %T, want transport.HTTPError", err)
	}
	if got, want := httpErr.StatusCode, http.StatusInternalServerError; got != want {
		t.Fatalf("StatusCode = %d, want %d", got, want)
	}
	if got, want := attempts, maxHTTPRetries+1; got != want {
		t.Fatalf("attempts = %d, want %d", got, want)
	}
	if got, want := result.Stats.Retries, maxHTTPRetries; got != want {
		t.Fatalf("Retries = %d, want %d", got, want)
	}
	if strings.Contains(err.Error(), "token-secret") {
		t.Fatalf("server failure leaked response body: %v", err)
	}
}

func TestNewHTTPClientRejectsUnsafeBaseURL(t *testing.T) {
	t.Parallel()

	_, err := NewHTTPClient(HTTPClientConfig{BaseURL: "https://user:pass@tempo.example.internal"})
	if err == nil {
		t.Fatal("NewHTTPClient() error = nil, want credentials rejected")
	}
}

func TestHTTPClientCollectsNoneAndCustomScopeTagValues(t *testing.T) {
	t.Parallel()

	var requestedPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.Path)
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{"name": "none", "tags": []string{"service.name"}},
					{"name": "scope", "tags": []string{"deployment.environment"}},
				},
			})
		case "/api/v2/search/tag/service.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{
					{"type": "string", "value": "checkout-api"},
					{"type": "string", "value": "payments-api"},
				},
			})
		case "/api/v2/search/tag/scope.deployment.environment/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{
					{"type": "string", "value": "production"},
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
		ScopeID:    "tempo-prod",
		InstanceID: "tempo-main",
		BaseURL:    server.URL,
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if !slices.Contains(requestedPaths, "/api/v2/search/tag/service.name/values") {
		t.Fatalf("requestedPaths = %v, want /api/v2/search/tag/service.name/values (not none.service.name)", requestedPaths)
	}
	var foundNone, foundCustom bool
	for _, sig := range res.Signals {
		if sig.SignalKind != SignalKindTagValues {
			continue
		}
		switch sig.TagName {
		case "service.name":
			foundNone = true
			if sig.TagScope != "none" {
				t.Fatalf("service.name TagScope = %q, want none", sig.TagScope)
			}
			if len(sig.DiscoveredTagValues) != 1 || sig.DiscoveredTagValues[0].Name != "service.name" ||
				!slices.Equal(sig.DiscoveredTagValues[0].Values, []string{"checkout-api", "payments-api"}) {
				t.Fatalf("none-scope DiscoveredTagValues = %#v, want plaintext service.name values", sig.DiscoveredTagValues)
			}
		case "scope.deployment.environment":
			foundCustom = true
			if sig.TagScope != "scope" {
				t.Fatalf("scope.deployment.environment TagScope = %q, want scope", sig.TagScope)
			}
			if len(sig.DiscoveredTagValues) != 1 || sig.DiscoveredTagValues[0].Name != "deployment.environment" ||
				!slices.Equal(sig.DiscoveredTagValues[0].Values, []string{"production"}) {
				t.Fatalf("custom-scope DiscoveredTagValues = %#v, want plaintext deployment.environment", sig.DiscoveredTagValues)
			}
			if sig.DeploymentEnvironment != "production" || sig.ResourceTags["deployment.environment"] != "production" {
				t.Fatalf("custom-scope scalar/ResourceTags = (%q, %#v), want production", sig.DeploymentEnvironment, sig.ResourceTags)
			}
		}
	}
	if !foundNone || !foundCustom {
		t.Fatalf("foundNone=%v foundCustom=%v, want both emitted (signals=%#v)", foundNone, foundCustom, res.Signals)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Fatalf("write JSON: %v", err)
	}
}

// assertRequestWindowIsRecent checks the tag-search window the client sent:
// start/end epoch seconds must bracket the collection under test. The
// extracted client stamps time.Now at collection, so the test pins a window
// around the call instead of a fixed generation timestamp.
func assertRequestWindowIsRecent(t *testing.T, requests []string, before time.Time) {
	t.Helper()
	after := time.Now().UTC()
	for _, raw := range requests {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse request URL %q: %v", raw, err)
		}
		values := parsed.Query()
		if values.Get("start") == "" || values.Get("end") == "" {
			continue
		}
		start, err := strconv.ParseInt(values.Get("start"), 10, 64)
		if err != nil {
			t.Fatalf("start = %q, want epoch seconds", values.Get("start"))
		}
		end, err := strconv.ParseInt(values.Get("end"), 10, 64)
		if err != nil {
			t.Fatalf("end = %q, want epoch seconds", values.Get("end"))
		}
		if start <= 0 || end <= start {
			t.Fatalf("window start=%d end=%d is not a positive range", start, end)
		}
		if end < before.Unix()-60 || end > after.Unix()+60 {
			t.Fatalf("end = %d, want within the collection window", end)
		}
		return
	}
	t.Fatalf("no request carried start/end query params: %#v", requests)
}

func assertNoRawQueryParam(t *testing.T, requests []string, key string) {
	t.Helper()
	for _, raw := range requests {
		parsed, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse request URL %q: %v", raw, err)
		}
		if parsed.Query().Get(key) != "" {
			t.Fatalf("request %q carried forbidden query param %q", raw, key)
		}
	}
}
