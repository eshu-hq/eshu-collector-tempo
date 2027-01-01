// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
	"github.com/eshu-hq/eshu-sdk/factschema/fixturepack"
	"gopkg.in/yaml.v3"

	"github.com/eshu-hq/eshu-collector-tempo/tempo"
)

const (
	producerFixturePath    = "testdata/conformance/producer-fixture.json"
	producerFixturePinPath = "testdata/conformance/producer-fixture.pin.json"

	conformancePlaceholderBaseURL = "https://tempo.example.test"
	conformanceTokenEnvName       = "TEMPO_CONFORMANCE_TOKEN"
	conformanceTokenSecret        = "tempo-conformance-secret-value"
	conformanceTenantEnvName      = "TEMPO_CONFORMANCE_TENANT"
	conformanceTenantSecret       = "tenant-conformance-acme"
)

// hostRewriteTransport forwards requests targeting the placeholder Tempo origin
// to a local httptest.Server while keeping target.BaseURL set to the
// placeholder HTTPS origin so SourceRef.URI, SanitizedURL, and FreshnessHint
// never observe ephemeral loopback addresses.
type hostRewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt hostRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = rt.target.Scheme
	cloned.URL.Host = rt.target.Host
	cloned.Host = rt.target.Host
	return rt.base.RoundTrip(cloned)
}

func newConformanceTempoServer(t *testing.T) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected HTTP method %s for %s", r.Method, r.URL.Path)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+conformanceTokenSecret {
			t.Errorf("Authorization header = %q, want bearer token", got)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if got := r.Header.Get("X-Scope-OrgID"); got != conformanceTenantSecret {
			t.Errorf("X-Scope-OrgID header = %q, want %q", got, conformanceTenantSecret)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		switch r.URL.Path {
		case "/api/echo":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("echo"))
		case "/api/v2/search/tags":
			writeConformanceJSON(t, w, map[string]any{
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
						},
					},
					{
						"name": "span",
						"tags": []string{
							"http.route",
							"user.email",
						},
					},
				},
			})
		case "/api/v2/search/tag/resource.service.name/values":
			writeTagValues(t, w, "checkout-api", "payments-worker")
		case "/api/v2/search/tag/resource.service.namespace/values":
			writeTagValues(t, w, "commerce")
		case "/api/v2/search/tag/resource.deployment.environment/values":
			writeTagValues(t, w, "production")
		case "/api/v2/search/tag/resource.k8s.namespace.name/values":
			writeTagValues(t, w, "commerce-prod")
		case "/api/v2/search/tag/resource.k8s.deployment.name/values":
			writeTagValues(t, w, "checkout-api", "payments-worker")
		case "/api/v2/search/tag/resource.k8s.cluster.name/values":
			writeTagValues(t, w, "prod-us-east-1")
		case "/api/metrics/query":
			serveConformanceMetricsQuery(t, w, r.URL.Query().Get("q"))
		default:
			t.Errorf("unexpected Tempo endpoint requested: %s", r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
}

func writeTagValues(t *testing.T, w http.ResponseWriter, values ...string) {
	t.Helper()
	items := make([]map[string]string, 0, len(values))
	for _, value := range values {
		items = append(items, map[string]string{"type": "string", "value": value})
	}
	writeConformanceJSON(t, w, map[string]any{"tagValues": items})
}

func serveConformanceMetricsQuery(t *testing.T, w http.ResponseWriter, q string) {
	t.Helper()
	labels := []map[string]any{
		{"key": "parent.resource.service.name", "value": map[string]string{"stringValue": "checkout-api"}},
		{"key": "resource.service.name", "value": map[string]string{"stringValue": "payments-worker"}},
		{"key": "parent.resource.service.namespace", "value": map[string]string{"stringValue": "commerce"}},
		{"key": "resource.service.namespace", "value": map[string]string{"stringValue": "commerce"}},
		{"key": "connection_type", "value": map[string]string{"stringValue": "http"}},
	}
	var value float64
	switch {
	case strings.Contains(q, "status = error"):
		value = 0.25
	case strings.Contains(q, "quantile_over_time"):
		// Tempo reports duration quantiles in nanoseconds (42.5 ms).
		value = 42500000
	case strings.Contains(q, "rate()"):
		value = 12.5
	default:
		t.Errorf("unexpected TraceQL metrics query: %q", q)
		http.Error(w, "bad query", http.StatusBadRequest)
		return
	}
	writeConformanceJSON(t, w, map[string]any{
		"series": []map[string]any{{
			"labels": labels,
			"value":  value,
		}},
	})
}

func writeConformanceJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("encode conformance response: %v", err)
	}
}

func conformanceRequest(fixedNow time.Time) Request {
	return Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim: sdk.Claim{
			ComponentID:   ComponentID,
			InstanceID:    "tempo-conformance",
			CollectorKind: CollectorKind,
			SourceSystem:  SourceSystem,
			Scope: sdk.Scope{
				ID:   "tempo:trace:conformance-prod",
				Kind: ScopeKind,
			},
			SourceRunID:  "run-conformance-1",
			GenerationID: "tempo:generation-conformance-1",
			WorkItemID:   "work-conformance-1",
			FencingToken: "fence-1",
			Attempt:      1,
			Deadline:     fixedNow.Add(5 * time.Minute),
			ConfigHandle: "component-config:tempo",
		},
		Contract: Contract(),
		Config: map[string]any{
			"targets": []map[string]any{{
				"provider":                "tempo",
				"scope_id":                "tempo:trace:conformance-prod",
				"instance_id":             "tempo-conformance-instance",
				"base_url":                conformancePlaceholderBaseURL,
				"token_env":               conformanceTokenEnvName,
				"tenant_id_env":           conformanceTenantEnvName,
				"resource_limit":          7,
				"max_tag_values_per_tag":  20,
				"enabled":                 true,
				"freshness_probe_enabled": true,
				"service_graph_enabled":   true,
				"lookback":                "1h",
			}},
			"limits": map[string]any{
				"maxRecordsPerClaim":  50000,
				"maxPayloadBytes":     1048576,
				"maxResultBytes":      3145728,
				"claimTimeoutSeconds": 300,
			},
		},
	}
}

func loadConformanceManifest(t *testing.T) conformance.Manifest {
	t.Helper()
	var manifest conformance.Manifest
	if err := yaml.Unmarshal(ManifestYAML, &manifest); err != nil {
		t.Fatalf("unmarshal manifest.yaml: %v", err)
	}
	return manifest
}

// trustedCoreFacts builds the authorization snapshot core derives for this
// component: every emitted kind is core-owned, granted to this collector kind
// at schema 1.0.0, and consumed by the observability reducer domain. Phases
// come from the test constant, never from the manifest under test.
func trustedCoreFacts(manifest conformance.Manifest) *conformance.CoreFactContext {
	trusted := &conformance.CoreFactContext{
		ComponentID:      ComponentID,
		ComponentVersion: manifest.Metadata.Version,
	}
	for _, kind := range FactKinds() {
		trusted.Facts = append(trusted.Facts, conformance.CoreFactAuthorization{
			Kind: kind,
			Emissions: []conformance.CoreFactEmission{{
				CollectorKind:  CollectorKind,
				SchemaVersions: []string{SchemaVersion},
			}},
			ReducerPhases:    []string{manifestReducerPhase},
			PayloadSchemaRef: kind,
		})
	}
	return trusted
}

// TestProducerFixtureConformance exercises the real Handler -> ClaimedSource ->
// HTTPClient Collect() path offline against a local httptest.Server, proving
// schema validity, manifest and SDK contract compliance, two-run determinism,
// share-safety/redaction, placeholder hosts, and committed fixture/pin parity.
func TestProducerFixtureConformance(t *testing.T) {
	t.Parallel()

	server := newConformanceTempoServer(t)
	defer server.Close()

	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse httptest server URL: %v", err)
	}
	httpClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: hostRewriteTransport{
			target: serverURL,
			base:   server.Client().Transport,
		},
	}

	fixedNow := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }
	env := map[string]string{
		conformanceTokenEnvName:  conformanceTokenSecret,
		conformanceTenantEnvName: conformanceTenantSecret,
	}
	handler := Handler{
		Getenv: func(key string) string { return env[key] },
		Now:    nowFn,
		ClientFactory: func(target tempo.TargetConfig) (tempo.EvidenceClient, error) {
			return tempo.NewHTTPClient(tempo.HTTPClientConfig{
				BaseURL: target.BaseURL,
				Client:  httpClient,
				Now:     nowFn,
			})
		},
	}

	collectOnce := func() (sdk.Result, error) {
		res := handler.Handle(context.Background(), conformanceRequest(fixedNow))
		if res.State != sdk.ResultComplete && res.State != sdk.ResultPartial {
			return sdk.Result{}, fmt.Errorf("collector returned non-success result state %q: %+v", res.State, res.Statuses)
		}
		return res, nil
	}

	manifest := loadConformanceManifest(t)
	contract := Contract()
	baseOpts := conformance.ProducerFixtureOptions{
		PayloadSchemas:          fixturepack.Schemas(),
		Contract:                &contract,
		Manifest:                &manifest,
		CoreFacts:               trustedCoreFacts(manifest),
		ReservedFactKinds:       FactKinds(),
		EnforcePlaceholderHosts: true,
	}

	if os.Getenv("UPDATE_PRODUCER_FIXTURE") == "1" {
		recorded, recErr := conformance.VerifyProducerFixture(conformance.VerifyProducerFixtureOptions{
			ProducerFixtureOptions: baseOpts,
			Collect:                collectOnce,
		})
		if recErr != nil {
			t.Fatalf("record producer fixture: %v", recErr)
		}
		writeCommittedProducerFixture(t, recorded)
	}

	committedJSON, err := os.ReadFile(producerFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", producerFixturePath, err)
	}
	committedPinRaw, err := os.ReadFile(producerFixturePinPath)
	if err != nil {
		t.Fatalf("read %s: %v", producerFixturePinPath, err)
	}
	var committedPin conformance.ProducerFixturePin
	if err := json.Unmarshal(committedPinRaw, &committedPin); err != nil {
		t.Fatalf("decode %s: %v", producerFixturePinPath, err)
	}
	if committedPin.SchemaVersion != conformance.ProducerFixturePinSchemaVersion {
		t.Fatalf("pin schema_version = %q, want %q", committedPin.SchemaVersion, conformance.ProducerFixturePinSchemaVersion)
	}

	artifact, err := conformance.VerifyProducerFixture(conformance.VerifyProducerFixtureOptions{
		ProducerFixtureOptions: baseOpts,
		Collect:                collectOnce,
		CommittedJSON:          committedJSON,
		CommittedSHA256:        committedPin.SHA256,
	})
	if err != nil {
		t.Fatalf("VerifyProducerFixture() failed: %v", err)
	}

	wantKinds := slices.Clone(FactKinds())
	slices.Sort(wantKinds)
	if !reflect.DeepEqual(artifact.FactKinds, wantKinds) {
		t.Fatalf("emitted fact kinds = %v, want all manifest kinds %v", artifact.FactKinds, wantKinds)
	}

	wantPin := artifact.Pin(producerFixturePath)
	if !reflect.DeepEqual(committedPin, wantPin) {
		t.Fatalf("committed pin = %+v, want %+v", committedPin, wantPin)
	}

	fixtureText := string(artifact.CanonicalJSON)
	for _, forbidden := range []string{
		conformanceTokenSecret,
		conformanceTenantSecret,
		"127.0.0.1",
		"localhost",
		"user.email",
	} {
		if strings.Contains(fixtureText, forbidden) {
			t.Errorf("canonical fixture leaked forbidden value %q", forbidden)
		}
	}
	if !strings.Contains(fixtureText, conformancePlaceholderBaseURL) {
		t.Errorf("canonical fixture missing placeholder base URL %q", conformancePlaceholderBaseURL)
	}
}

func writeCommittedProducerFixture(t *testing.T, artifact conformance.ProducerFixtureArtifact) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(producerFixturePath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(producerFixturePath), err)
	}
	if err := os.WriteFile(producerFixturePath, artifact.CanonicalJSON, 0o644); err != nil {
		t.Fatalf("write %s: %v", producerFixturePath, err)
	}
	pinBytes, err := json.MarshalIndent(artifact.Pin(producerFixturePath), "", "  ")
	if err != nil {
		t.Fatalf("marshal pin: %v", err)
	}
	if err := os.WriteFile(producerFixturePinPath, append(pinBytes, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", producerFixturePinPath, err)
	}
}
