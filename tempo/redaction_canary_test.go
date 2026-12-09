// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-sdk/factschema"
)

// TestRedactionCanaryEnforcesStructuralAllowlistAndNeverFetchesRawTraces proves
// the core structural redaction invariants:
//   - never calls /api/traces/{id} or /api/search
//   - collects all 6 default structural resource tags in plaintext
//   - never fetches or emits non-allowlisted tags or user PII even when listed
//     in tag_value_names
//   - strips credentials, sensitive query params, and fragments from URI fields
//   - drops arbitrary extra labels from TraceQL service-graph metrics
func TestRedactionCanaryEnforcesStructuralAllowlistAndNeverFetchesRawTraces(t *testing.T) {
	t.Parallel()

	const (
		piiEmail   = "canary-alice.pii@example.invalid"
		piiSSN     = "999-00-1234-CANARY"
		authSecret = "Bearer-CANARY-SECRET-JWT"
		dbQuery    = "SELECT password FROM users WHERE id=42"
		uriUser    = "canary-uri-user"
		uriPass    = "canary-uri-pass"
		uriToken   = "canary-query-token"
		uriFrag    = "canary-fragment-secret"
		tenantRaw  = "canary-tenant-org-secret"
	)

	var calledPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calledPaths = append(calledPaths, r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/api/traces") || r.URL.Path == "/api/search" {
			t.Errorf("FORBIDDEN raw trace endpoint called: %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{
					{
						"name": "resource",
						"tags": []string{
							"service.name",
							"service.namespace",
							"deployment.environment",
							"k8s.namespace.name",
							"k8s.deployment.name",
							"k8s.cluster.name",
							"user.email",
							"user.ssn",
						},
					},
					{
						"name": "span",
						"tags": []string{
							"http.method",
							"http.request.header.authorization",
							"db.statement",
						},
					},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{
					{"type": "string", "value": "checkout-api"},
					{"type": "string", "value": "payments-worker"},
				},
			})
		case "/api/v2/search/tag/resource.service.namespace/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "payments"}},
			})
		case "/api/v2/search/tag/resource.deployment.environment/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "production"}},
			})
		case "/api/v2/search/tag/resource.k8s.namespace.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "prod-payments"}},
			})
		case "/api/v2/search/tag/resource.k8s.deployment.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "checkout-api"}},
			})
		case "/api/v2/search/tag/resource.k8s.cluster.name/values":
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "prod-us-east-1"}},
			})
		case "/api/v2/search/tag/resource.user.email/values":
			t.Errorf("FORBIDDEN non-allowlisted tag values fetched: %s", r.URL.Path)
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": piiEmail}}})
		case "/api/v2/search/tag/resource.user.ssn/values":
			t.Errorf("FORBIDDEN non-allowlisted tag values fetched: %s", r.URL.Path)
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": piiSSN}}})
		case "/api/v2/search/tag/span.http.request.header.authorization/values":
			t.Errorf("FORBIDDEN non-allowlisted tag values fetched: %s", r.URL.Path)
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": authSecret}}})
		case "/api/v2/search/tag/span.db.statement/values":
			t.Errorf("FORBIDDEN non-allowlisted tag values fetched: %s", r.URL.Path)
			writeJSON(t, w, map[string]any{"tagValues": []map[string]any{{"type": "string", "value": dbQuery}}})
		case "/api/metrics/query":
			writeJSON(t, w, map[string]any{
				"series": []map[string]any{{
					"promLabels": map[string]string{
						"parent.resource.service.name": "api-gateway",
						"resource.service.name":        "checkout-api",
						"user.email":                   piiEmail,
						"db.statement":                 dbQuery,
					},
					"value": 4.2,
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	httpClient, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: server.URL,
		Client:  server.Client(),
		Now:     func() time.Time { return parityObservedAt },
	})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}

	// Simulate an activation whose BaseURL carried credentials/query/fragment
	// into SourceRef.URI (via custom ClientFactory so HTTPClient still talks to
	// httptest server while TargetConfig.BaseURL tests envelope URI sanitization).
	source, err := NewClaimedSource(SourceConfig{
		CollectorInstanceID: "collector-tempo-parity",
		Targets: []TargetConfig{{
			ScopeID:    "tempo:parity:prod",
			InstanceID: "tempo-parity",
			BaseURL:    "https://" + uriUser + ":" + uriPass + "@tempo.example.test/api?token=" + uriToken + "&x-scope-orgid=" + tenantRaw + "&safe=1#" + uriFrag,
			TenantID:   tenantRaw,
			// Attempt to request non-allowlisted PII tags alongside allowlisted tags.
			TagValueNames: []string{
				"resource.service.name",
				"resource.service.namespace",
				"resource.deployment.environment",
				"resource.k8s.namespace.name",
				"resource.k8s.deployment.name",
				"resource.k8s.cluster.name",
				"resource.user.email",
				"resource.user.ssn",
				"span.http.request.header.authorization",
				"span.db.statement",
			},
			Enabled:             true,
			ServiceGraphEnabled: true,
			Lookback:            time.Hour,
		}},
		ClientFactory: func(TargetConfig) (EvidenceClient, error) { return httpClient, nil },
		Now:           func() time.Time { return parityObservedAt },
	})
	if err != nil {
		t.Fatalf("NewClaimedSource() error = %v", err)
	}
	res, err := source.Collect(context.Background(), testClaim())
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}

	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("json.Marshal(result) error = %v", err)
	}
	wire := string(encoded)
	for _, forbidden := range []string{
		piiEmail, piiSSN, authSecret, dbQuery,
		uriUser, uriPass, uriToken, uriFrag, tenantRaw,
	} {
		if strings.Contains(wire, forbidden) {
			t.Fatalf("redaction canary leaked forbidden string %q into serialized result", forbidden)
		}
	}

	// Positive controls: all 6 structural tags were decoded cleanly via factschema.
	seenScalar := map[string]string{}
	seenDiscovered := map[string][]string{}
	for _, fact := range res.Facts {
		if fact.SourceRef.URI != "https://tempo.example.test/api?safe=1" {
			t.Errorf("fact %q SourceRef.URI = %q, want sanitized URI", fact.Kind, fact.SourceRef.URI)
		}
		if fact.Kind != KindObservedTraceSignal {
			continue
		}
		decoded, decErr := factschema.DecodeObservabilityObservedTraceSignal(factschema.Envelope{
			FactKind:      fact.Kind,
			SchemaVersion: fact.SchemaVersion,
			Payload:       fact.Payload,
		})
		if decErr != nil {
			t.Fatalf("DecodeObservabilityObservedTraceSignal() error = %v", decErr)
		}
		for _, set := range decoded.DiscoveredTagValues {
			seenDiscovered[set.Name] = set.Values
		}
		if decoded.ServiceNamespace != nil {
			seenScalar["service.namespace"] = *decoded.ServiceNamespace
		}
		if decoded.DeploymentEnvironment != nil {
			seenScalar["deployment.environment"] = *decoded.DeploymentEnvironment
		}
		if decoded.K8sNamespaceName != nil {
			seenScalar["k8s.namespace.name"] = *decoded.K8sNamespaceName
		}
		if decoded.K8sDeploymentName != nil {
			seenScalar["k8s.deployment.name"] = *decoded.K8sDeploymentName
		}
		if decoded.K8sClusterName != nil {
			seenScalar["k8s.cluster.name"] = *decoded.K8sClusterName
		}
	}
	if !slices.Equal(seenDiscovered["service.name"], []string{"checkout-api", "payments-worker"}) {
		t.Fatalf("discovered service.name = %v, want [checkout-api payments-worker]", seenDiscovered["service.name"])
	}
	for k, want := range map[string]string{
		"service.namespace":      "payments",
		"deployment.environment": "production",
		"k8s.namespace.name":     "prod-payments",
		"k8s.deployment.name":    "checkout-api",
		"k8s.cluster.name":       "prod-us-east-1",
	} {
		if seenScalar[k] != want {
			t.Errorf("scalar %q = %q, want %q", k, seenScalar[k], want)
		}
	}
	if len(calledPaths) == 0 {
		t.Fatal("expected HTTP calls to Tempo metadata endpoints")
	}
}

func TestCustomAllowedTagsOverridesDefaultAllowlist(t *testing.T) {
	t.Parallel()

	var fetched []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/tags":
			writeJSON(t, w, map[string]any{
				"scopes": []map[string]any{{
					"name": "resource",
					"tags": []string{"service.name", "deployment.environment", "k8s.cluster.name"},
				}},
			})
		default:
			fetched = append(fetched, r.URL.Path)
			writeJSON(t, w, map[string]any{
				"tagValues": []map[string]any{{"type": "string", "value": "only-service"}},
			})
		}
	}))
	defer server.Close()

	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: server.URL, Client: server.Client()})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	res, err := client.CollectObservedMetadata(t.Context(), TargetConfig{
		ScopeID:     "tempo-prod",
		InstanceID:  "tempo-main",
		BaseURL:     server.URL,
		AllowedTags: []string{"service.name"},
	})
	if err != nil {
		t.Fatalf("CollectObservedMetadata() error = %v", err)
	}
	if !slices.Equal(fetched, []string{"/api/v2/search/tag/resource.service.name/values"}) {
		t.Fatalf("fetched tag value paths = %v, want only resource.service.name", fetched)
	}
	if len(res.Signals) != 2 {
		t.Fatalf("len(Signals) = %d, want 1 tag_set + 1 service.name tag_values", len(res.Signals))
	}
	if res.Signals[1].ServiceName != "only-service" {
		t.Fatalf("ServiceName = %q, want only-service", res.Signals[1].ServiceName)
	}
}
