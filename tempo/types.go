// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"slices"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
	"go.opentelemetry.io/otel/trace"
)

const (
	// CollectorKind is the durable collector family identifier for live Tempo
	// trace-signal metadata.
	CollectorKind = "tempo"
	// ProviderTempo identifies Grafana Tempo API evidence.
	ProviderTempo = "tempo"
	// ScopeKindTraceSource identifies one configured Tempo API target.
	ScopeKindTraceSource = "trace_source"

	// SourceClassObserved marks live provider evidence.
	SourceClassObserved = "observed"
	// SourceKindTempo marks Tempo provider evidence.
	SourceKindTempo = "tempo"

	// RedactionVersion is the metadata-only Tempo redaction policy.
	RedactionVersion = "observability-live-tempo-v1"
)

// FailureClass is the bounded provider failure label stored in workflow status
// and telemetry.
type FailureClass = string

const (
	// FailureAuthDenied marks missing or unauthorized Tempo credentials.
	FailureAuthDenied FailureClass = string(transport.FailureAuthDenied)
	// FailureRateLimited marks Tempo rate limiting as retryable.
	FailureRateLimited FailureClass = string(transport.FailureRateLimited)
	// FailureRetryable marks transport or server-side failures as retryable.
	FailureRetryable FailureClass = string(transport.FailureRetryable)
	// FailureTerminal marks malformed provider responses or unsupported setup.
	FailureTerminal FailureClass = string(transport.FailureTerminal)
)

// ProviderFailure carries a bounded failure class without provider response
// bodies or credential-bearing request details.
type ProviderFailure = transport.ProviderFailure

// ProviderHTTPError describes a bounded non-success HTTP response.
type ProviderHTTPError = transport.HTTPError

const (
	// ResourceClassTraceSignal marks a Tempo trace-signal observation.
	ResourceClassTraceSignal = "trace_signal"
	// ResourceClassServiceGraphEdge marks a Tempo service-graph edge observation.
	ResourceClassServiceGraphEdge = "service_graph_edge"
	// SignalKindTagSet marks discovered Tempo tag names.
	SignalKindTagSet = "tag_set"
	// SignalKindTagValues marks bounded Tempo tag-value metadata.
	SignalKindTagValues = "tag_values"
	// SignalKindFreshnessProbe marks Tempo query-frontend readiness metadata.
	SignalKindFreshnessProbe = "freshness_probe"
)

// defaultAllowedStructuralTags is the default structural OpenTelemetry resource
// tag allowlist emitted in plaintext on observability.observed_trace_signal.
var defaultAllowedStructuralTags = []string{
	"deployment.environment",
	"k8s.cluster.name",
	"k8s.deployment.name",
	"k8s.namespace.name",
	"service.name",
	"service.namespace",
}

// DefaultAllowedStructuralTags returns a sorted copy of the default allowlisted
// structural OpenTelemetry resource tags.
func DefaultAllowedStructuralTags() []string {
	return slices.Clone(defaultAllowedStructuralTags)
}

const (
	// FreshnessCurrent marks a live response observed during the current scan.
	FreshnessCurrent = "current"
	// FreshnessUnknown marks a source-local freshness gap.
	FreshnessUnknown = "unknown"
	// FreshnessStale marks live evidence older than the configured freshness window.
	FreshnessStale = "stale"
	// FreshnessPermissionHidden marks provider data hidden by credentials.
	FreshnessPermissionHidden = "permission_hidden"
)

const (
	// OutcomeObserved marks live provider evidence that was accepted.
	OutcomeObserved = "observed"
	// OutcomePartial marks an incomplete source-local read.
	OutcomePartial = "partial"
	// OutcomePermissionHidden marks evidence hidden by provider permissions.
	OutcomePermissionHidden = "permission_hidden"
	// OutcomeUnsupported marks a provider endpoint outside the supported API.
	OutcomeUnsupported = "unsupported"
	// OutcomeRejected marks malformed or unsafe source data.
	OutcomeRejected = "rejected"
	// OutcomeStale marks accepted evidence outside the configured freshness window.
	OutcomeStale = "stale"
)

const (
	// MatchStateNotCompared means reducer comparison has not run.
	MatchStateNotCompared = "not_compared"
	// MatchStateMatchedDeclared means a live identity has a declared counterpart.
	MatchStateMatchedDeclared = "matched_declared"
)

const (
	// WarningManualProviderResource marks manual provider-only resources.
	WarningManualProviderResource = "manual_provider_resource"
	// WarningPermissionHidden marks permission-hidden provider data.
	WarningPermissionHidden = "permission_hidden"
	// WarningRateLimited marks provider rate limiting.
	WarningRateLimited = "rate_limited"
	// WarningUnsupported marks an unsupported provider endpoint.
	WarningUnsupported = "unsupported"
	// WarningPartial marks a partial read.
	WarningPartial = "partial"
	// WarningStale marks provider evidence older than the freshness window.
	WarningStale = "stale"
	// WarningHighCardinality marks rejected high-cardinality tag values.
	WarningHighCardinality = "high_cardinality_rejected"
	// WarningTruncated marks a bounded response truncated by a configured cap.
	WarningTruncated = "truncated"
)

// EnvelopeContext carries durable fact-envelope identity for Tempo facts.
// Fencing stays host-enforced from claim.fencing_token at cutover: there is
// intentionally no fencing counterpart in this emission half.
// SourceURI carries the target base URL because the collector-sdk Fact wire
// shape requires source_ref.uri; the in-tree envelope has no URI counterpart.
type EnvelopeContext struct {
	ScopeID             string
	GenerationID        string
	CollectorInstanceID string
	ObservedAt          time.Time
	SourceURI           string
	SourceInstanceID    string
}

// SourceInstance is one bounded Tempo source observation.
type SourceInstance struct {
	Provider          string
	SourceInstanceID  string
	TenantPresent     bool
	TenantFingerprint string
	TenantRedacted    bool
}

// TraceSignal is one bounded live Tempo tag, tag-value, or freshness
// observation. Plaintext tag values are strictly limited to allowlisted
// structural resource tags; raw spans and arbitrary attributes never enter.
type TraceSignal struct {
	ProviderObjectID      string
	SignalKind            string
	TagScope              string
	TagName               string
	TagKeys               []string
	TagValueCount         int
	TagValueHashes        []string
	ServiceName           string
	ServiceNamespace      string
	DeploymentEnvironment string
	K8sNamespaceName      string
	K8sDeploymentName     string
	K8sClusterName        string
	ResourceTags          map[string]string
	DiscoveredTagValues   []observabilityv1.LabelValueSet
	Query                 string
	QueryRedacted         bool
	DeclaredMatchState    string
	FreshnessState        string
	Outcome               string
	ManuallyCreated       bool
}

// ServiceGraphEdge is one bounded live service-to-service call edge observed
// from Tempo TraceQL metrics.
type ServiceGraphEdge struct {
	ClientService   string
	ServerService   string
	ClientNamespace string
	ServerNamespace string
	ConnectionType  string
	RequestRate     *float64
	ErrorRate       *float64
	RequestCount    *int64
	ErrorCount      *int64
	P95LatencyMs    *float64
	WindowSeconds   int64
}

// Warning is one bounded coverage or redaction warning.
type Warning struct {
	ResourceClass string
	ResourceID    string
	Reason        string
}

// CollectionStats carries bounded counters for telemetry and tests.
type CollectionStats struct {
	PagesFetched            int
	Signals                 int
	ServiceGraphEdges       int
	Warnings                int
	Redactions              int
	RateLimits              int
	Retries                 int
	Stale                   int
	HighCardinalityRejected int
	Truncated               bool
	Partial                 bool
}

// CollectionResult is one bounded Tempo metadata snapshot.
type CollectionResult struct {
	Source            SourceInstance
	Signals           []TraceSignal
	ServiceGraphEdges []ServiceGraphEdge
	Warnings          []Warning
	ObservedAt        time.Time
	Stats             CollectionStats
}

// EvidenceClient fetches bounded Tempo metadata for one target.
type EvidenceClient interface {
	CollectObservedMetadata(context.Context, TargetConfig) (CollectionResult, error)
}

// ClientFactory builds a Tempo evidence client for a validated target.
type ClientFactory func(TargetConfig) (EvidenceClient, error)

// SourceConfig configures one claim-driven Tempo source.
type SourceConfig struct {
	CollectorInstanceID string
	Targets             []TargetConfig
	ClientFactory       ClientFactory
	Now                 func() time.Time
	Metrics             MetricsRecorder
	Tracer              trace.Tracer
}

// TargetConfig describes one Tempo API target. Token and TenantID carry
// values the host resolved from the operator's token_env and
// tenant_id_env references; this package never reads the environment
// itself. Instance selection and env resolution stay core-owned. The
// token is optional: an empty token means unauthenticated Tempo, while a
// named-but-unset variable fails closed at the core-owned config layer
// before this package ever sees it.
type TargetConfig struct {
	ScopeID              string
	InstanceID           string
	BaseURL              string
	PathPrefix           string
	Token                string
	TenantID             string
	ResourceLimit        int
	AllowedTags          []string
	TagValueNames        []string
	MaxTagValuesPerTag   int
	StaleAfter           time.Duration
	Enabled              bool
	DeclaredIDs          map[string]struct{}
	ObservedOnlyHint     bool
	FreshnessProbeEnable bool
	ServiceGraphEnabled  bool
	Lookback             time.Duration
}

// HTTPClientConfig configures the bounded Tempo REST client.
type HTTPClientConfig struct {
	BaseURL string
	Client  HTTPDoer
	Now     func() time.Time
}

// HTTPDoer is the subset of http.Client used by the Tempo client.
type HTTPDoer = transport.HTTPDoer
