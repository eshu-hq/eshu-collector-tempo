// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// manifestFacts is the subset of manifest.yaml this repository asserts: the
// component identity, the SDK protocol, digest-pinned placeholder artifacts,
// the emitted fact kinds with their schema versions and source confidence,
// and the reserved telemetry metricsPrefix. The manifest is hand-maintained
// and tiny; a line scanner keeps this package free of a YAML dependency for
// one gate.
type manifestFacts struct {
	apiVersion        string
	kind              string
	id                string
	version           string
	sdkProtocol       string
	adapter           string
	collectorKinds    []string
	artifactImages    []string
	emittedKinds      map[string][]string
	emittedConfidence map[string][]string
	emittedSchemaRefs map[string]string
	metricsPrefix     string
}

// loadManifestFacts scans manifest.yaml for the asserted subset.
func loadManifestFacts(t *testing.T) manifestFacts {
	t.Helper()

	raw, err := os.ReadFile("manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	facts := manifestFacts{
		emittedKinds:      map[string][]string{},
		emittedConfidence: map[string][]string{},
		emittedSchemaRefs: map[string]string{},
	}
	var (
		inEmitted    bool
		inTelemetry  bool
		inList       string // "versions" or "confidence" for the current kind
		currentKind  string
		currentImage bool
	)
	_ = currentImage
	for _, line := range strings.Split(string(raw), "\n") {
		stripped := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		// A new two-space spec section ends the emittedFacts and telemetry blocks.
		if indent == 2 && strings.HasSuffix(stripped, ":") {
			inEmitted = stripped == "emittedFacts:"
			inTelemetry = stripped == "telemetry:"
			inList = ""
			if inEmitted || inTelemetry {
				continue
			}
		}
		if inTelemetry {
			if strings.HasPrefix(stripped, "metricsPrefix:") {
				facts.metricsPrefix = fieldValue(stripped, "metricsPrefix:")
			}
			continue
		}
		switch {
		case strings.HasPrefix(stripped, "apiVersion:"):
			facts.apiVersion = fieldValue(stripped, "apiVersion:")
		case strings.HasPrefix(stripped, "kind:") && facts.kind == "":
			facts.kind = fieldValue(stripped, "kind:")
		case strings.HasPrefix(stripped, "id:") && facts.id == "":
			facts.id = fieldValue(stripped, "id:")
		case strings.HasPrefix(stripped, "version:") && facts.version == "" && !inEmitted:
			facts.version = fieldValue(stripped, "version:")
		case strings.HasPrefix(stripped, "sdkProtocol:"):
			facts.sdkProtocol = fieldValue(stripped, "sdkProtocol:")
		case strings.HasPrefix(stripped, "adapter:"):
			facts.adapter = fieldValue(stripped, "adapter:")
		case strings.HasPrefix(stripped, "image:"):
			facts.artifactImages = append(facts.artifactImages, fieldValue(stripped, "image:"))
		}
		if !inEmitted {
			if strings.HasPrefix(stripped, "- ") {
				if v := fieldValue(stripped, "-"); v == CollectorKind {
					facts.collectorKinds = append(facts.collectorKinds, v)
				}
			}
			continue
		}
		switch {
		case strings.HasPrefix(stripped, "- kind:"):
			currentKind = fieldValue(stripped, "- kind:")
			facts.emittedKinds[currentKind] = nil
			inList = ""
		case strings.HasPrefix(stripped, "payloadSchemaRef:"):
			if currentKind != "" {
				facts.emittedSchemaRefs[currentKind] = fieldValue(stripped, "payloadSchemaRef:")
			}
		case strings.HasPrefix(stripped, "schemaVersions:"):
			inList = "versions"
			facts.emittedKinds[currentKind] = appendInlineList(facts.emittedKinds[currentKind], stripped)
			if len(facts.emittedKinds[currentKind]) > 0 {
				inList = ""
			}
		case strings.HasPrefix(stripped, "sourceConfidence:"):
			inList = "confidence"
			facts.emittedConfidence[currentKind] = appendInlineList(facts.emittedConfidence[currentKind], stripped)
			if len(facts.emittedConfidence[currentKind]) > 0 {
				inList = ""
			}
		case strings.HasPrefix(stripped, "- ") && inList != "" && currentKind != "":
			v := fieldValue(stripped, "-")
			if inList == "versions" {
				facts.emittedKinds[currentKind] = append(facts.emittedKinds[currentKind], v)
			} else {
				facts.emittedConfidence[currentKind] = append(facts.emittedConfidence[currentKind], v)
			}
		case strings.HasSuffix(stripped, ":"):
			inList = ""
		}
	}
	return facts
}

// fieldValue returns the scalar after a "key:" or "-" prefix with surrounding
// quotes and whitespace trimmed.
func fieldValue(line, prefix string) string {
	return strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, prefix)), "\"'")
}

// appendInlineList appends flow-style ["a", "b"] items found on one line.
func appendInlineList(dst []string, line string) []string {
	start, end := strings.Index(line, "["), strings.Index(line, "]")
	if start < 0 || end < 0 || end < start {
		return dst
	}
	for _, item := range strings.Split(line[start+1:end], ",") {
		if v := strings.Trim(item, " \"'"); v != "" {
			dst = append(dst, v)
		}
	}
	return dst
}

// digestPinned reports whether image carries a full sha256 digest reference.
func digestPinned(image string) bool {
	at := strings.LastIndex(image, "@sha256:")
	if at < 0 {
		return false
	}
	digest := image[at+len("@sha256:"):]
	if len(digest) != 64 {
		return false
	}
	for _, c := range digest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// placeholderDigest is the artifact digest the repository manifest carries
// permanently. manifest.yaml is go:embed'ed into the binary, so a digest
// written into it would belong to an older build than the image that embeds
// it. The deployed digest is stamped at deploy time by `collector seed
// --image-ref` instead (README, "Image and seeding").
const placeholderDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

// isPlaceholderImage reports whether image names the placeholder digest.
func isPlaceholderImage(image string) bool {
	return strings.HasSuffix(image, "@"+placeholderDigest)
}

// TestManifestMatchesContract proves the component manifest matches the
// collector contract: the task-pinned id, the SDK protocol, digest-pinned
// placeholder artifacts, and exactly the four emitted observability kinds
// at 1.0.0 reported, each with a payloadSchemaRef equal to its kind.
func TestManifestMatchesContract(t *testing.T) {
	t.Parallel()

	manifest := loadManifestFacts(t)
	if manifest.apiVersion != "eshu.dev/v1alpha1" {
		t.Fatalf("apiVersion = %q, want eshu.dev/v1alpha1", manifest.apiVersion)
	}
	if manifest.kind != "ComponentPackage" {
		t.Fatalf("kind = %q, want ComponentPackage", manifest.kind)
	}
	if manifest.id != ComponentID {
		t.Fatalf("metadata.id = %q, want %q", manifest.id, ComponentID)
	}
	if manifest.id != "dev.eshu.collector.tempo" {
		t.Fatalf("metadata.id = %q, want the task-pinned dev.eshu.collector.tempo", manifest.id)
	}
	if manifest.version != Version {
		t.Fatalf("metadata.version = %q, want %q", manifest.version, Version)
	}
	if manifest.sdkProtocol != "collector-sdk/v1alpha1" {
		t.Fatalf("sdkProtocol = %q, want collector-sdk/v1alpha1", manifest.sdkProtocol)
	}
	if manifest.adapter != "process" {
		t.Fatalf("adapter = %q, want process", manifest.adapter)
	}
	if !reflect.DeepEqual(manifest.collectorKinds, []string{CollectorKind}) {
		t.Fatalf("collectorKinds = %v, want [%s]", manifest.collectorKinds, CollectorKind)
	}
	if len(manifest.artifactImages) == 0 {
		t.Fatal("manifest declares no artifacts")
	}
	for _, image := range manifest.artifactImages {
		if !digestPinned(image) {
			t.Fatalf("artifact image %q is not digest-pinned", image)
		}
		if strings.Contains(image, ":latest") {
			t.Fatalf("artifact image %q uses a mutable tag", image)
		}
		if !isPlaceholderImage(image) {
			t.Fatalf("artifact image %q is not the placeholder digest: do not commit a real digest "+
				"(the manifest is embedded in the image); stamp the deployed one with collector seed --image-ref", image)
		}
	}
	wantKinds := map[string][]string{}
	for _, kind := range FactKinds() {
		wantKinds[kind] = []string{SchemaVersion}
	}
	if !reflect.DeepEqual(manifest.emittedKinds, wantKinds) {
		t.Fatalf("manifest kinds = %v, contract kinds = %v", manifest.emittedKinds, wantKinds)
	}
	for kind, confidence := range manifest.emittedConfidence {
		if !reflect.DeepEqual(confidence, []string{"reported"}) {
			t.Fatalf("kind %q confidence=%v, want [reported]", kind, confidence)
		}
	}
	for _, kind := range FactKinds() {
		if ref := manifest.emittedSchemaRefs[kind]; ref != kind {
			t.Fatalf("kind %q payloadSchemaRef=%q, want the kind itself", kind, ref)
		}
	}
	wantOrderedKinds := []string{
		"observability.source_instance",
		"observability.observed_trace_signal",
		"observability.coverage_warning",
		"observability.service_graph_edge",
	}
	if !reflect.DeepEqual(FactKinds(), wantOrderedKinds) {
		t.Fatalf("FactKinds() = %v, want exactly %v", FactKinds(), wantOrderedKinds)
	}
	if manifest.metricsPrefix != MetricsPrefix {
		t.Fatalf("telemetry.metricsPrefix = %q, want %q", manifest.metricsPrefix, MetricsPrefix)
	}
	if manifest.metricsPrefix != "eshu_dp_tempo_" {
		t.Fatalf("telemetry.metricsPrefix = %q, want eshu_dp_tempo_", manifest.metricsPrefix)
	}
}

type grantExampleEntry struct {
	ExpiresAt      string   `json:"expires_at"`
	Kind           string   `json:"kind"`
	ProducerID     string   `json:"producer_id"`
	Revoked        bool     `json:"revoked"`
	SchemaVersions []string `json:"schema_versions"`
	Scope          string   `json:"scope"`
	Version        string   `json:"version"`
}

// TestGrantExampleMatchesContract pins grant.example.json against the
// collector contract and manifest metadata so drift in kind order, schema
// versions, producer identity, scope, or version fails tests.
func TestGrantExampleMatchesContract(t *testing.T) {
	t.Parallel()

	manifest := loadManifestFacts(t)
	raw, err := os.ReadFile("grant.example.json")
	if err != nil {
		t.Fatalf("read grant.example.json: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var grants []grantExampleEntry
	if err := dec.Decode(&grants); err != nil {
		t.Fatalf("decode grant.example.json: %v", err)
	}
	if dec.More() {
		t.Fatal("grant.example.json contains trailing JSON tokens")
	}

	wantKinds := FactKinds()
	if len(grants) != len(wantKinds) {
		t.Fatalf("grant count = %d, want %d (%v)", len(grants), len(wantKinds), wantKinds)
	}
	gotKinds := make([]string, 0, len(grants))
	for i, grant := range grants {
		gotKinds = append(gotKinds, grant.Kind)
		if grant.ProducerID != ProducerID {
			t.Fatalf("grants[%d].producer_id = %q, want %q", i, grant.ProducerID, ProducerID)
		}
		if grant.Scope != CollectorKind {
			t.Fatalf("grants[%d].scope = %q, want %q", i, grant.Scope, CollectorKind)
		}
		if grant.Version != manifest.version {
			t.Fatalf("grants[%d].version = %q, want manifest metadata.version %q", i, grant.Version, manifest.version)
		}
		if !reflect.DeepEqual(grant.SchemaVersions, []string{SchemaVersion}) {
			t.Fatalf("grants[%d].schema_versions = %v, want [%s]", i, grant.SchemaVersions, SchemaVersion)
		}
		if grant.Revoked {
			t.Fatalf("grants[%d].revoked = true, want false", i)
		}
		if _, err := time.Parse(time.RFC3339, grant.ExpiresAt); err != nil {
			t.Fatalf("grants[%d].expires_at = %q is not RFC3339: %v", i, grant.ExpiresAt, err)
		}
	}
	if !reflect.DeepEqual(gotKinds, wantKinds) {
		t.Fatalf("grant kinds = %v, want %v in manifest order", gotKinds, wantKinds)
	}
}
