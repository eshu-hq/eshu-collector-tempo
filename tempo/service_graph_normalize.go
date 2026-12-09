// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema"
	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

func applyRequestSeries(
	response traceQLMetricsResponse,
	windowSeconds int64,
	edges map[serviceGraphEdgeKey]*ServiceGraphEdge,
	latestSample *time.Time,
) {
	for _, series := range response.Series {
		key, ok := extractEdgeKey(series)
		if !ok {
			continue
		}
		edge := ensureEdge(edges, key, windowSeconds)
		val, sampleAt, hasVal := extractSeriesValue(series)
		updateLatestSample(latestSample, sampleAt)
		if !hasVal {
			continue
		}
		if rate, valid := validNonNegativeFloat(val); valid {
			edge.RequestRate = float64Ptr(rate)
			if count, countOK := rateToCount(rate, windowSeconds); countOK {
				edge.RequestCount = int64Ptr(count)
			}
		}
	}
}

func applyErrorSeries(
	response traceQLMetricsResponse,
	windowSeconds int64,
	edges map[serviceGraphEdgeKey]*ServiceGraphEdge,
	latestSample *time.Time,
) {
	for _, series := range response.Series {
		key, ok := extractEdgeKey(series)
		if !ok {
			continue
		}
		edge, exists := edges[key]
		if !exists {
			continue
		}
		val, sampleAt, hasVal := extractSeriesValue(series)
		updateLatestSample(latestSample, sampleAt)
		if !hasVal {
			continue
		}
		if rate, valid := validNonNegativeFloat(val); valid {
			edge.ErrorRate = float64Ptr(rate)
			if count, countOK := rateToCount(rate, windowSeconds); countOK {
				edge.ErrorCount = int64Ptr(count)
			}
		}
	}
}

func applyLatencySeries(
	response traceQLMetricsResponse,
	edges map[serviceGraphEdgeKey]*ServiceGraphEdge,
	latestSample *time.Time,
) {
	for _, series := range response.Series {
		key, ok := extractEdgeKey(series)
		if !ok {
			continue
		}
		edge, exists := edges[key]
		if !exists {
			continue
		}
		val, sampleAt, hasVal := extractSeriesValue(series)
		updateLatestSample(latestSample, sampleAt)
		if !hasVal {
			continue
		}
		// Tempo TraceQL duration intrinsic is in nanoseconds; convert to ms.
		if ms, valid := validNonNegativeFloat(val / 1e6); valid {
			edge.P95LatencyMs = float64Ptr(ms)
		}
	}
}

func ensureEdge(
	edges map[serviceGraphEdgeKey]*ServiceGraphEdge,
	key serviceGraphEdgeKey,
	windowSeconds int64,
) *ServiceGraphEdge {
	if existing, ok := edges[key]; ok {
		return existing
	}
	edge := &ServiceGraphEdge{
		ClientService:   key.ClientService,
		ServerService:   key.ServerService,
		ClientNamespace: key.ClientNamespace,
		ServerNamespace: key.ServerNamespace,
		ConnectionType:  key.ConnectionType,
		WindowSeconds:   windowSeconds,
	}
	edges[key] = edge
	return edge
}

func extractEdgeKey(series traceQLMetricSeries) (serviceGraphEdgeKey, bool) {
	promLabels := decodePromLabels(series.PromLabels)
	labels := make(map[string]string, len(series.Labels)+len(promLabels))
	for k, v := range promLabels {
		if trimmedKey, trimmedVal := strings.TrimSpace(k), strings.TrimSpace(v); trimmedKey != "" && trimmedVal != "" {
			labels[trimmedKey] = trimmedVal
		}
	}
	for _, label := range series.Labels {
		key := strings.TrimSpace(label.Key)
		val := decodeTraceQLLabelValue(label.Value)
		if key != "" && val != "" {
			labels[key] = val
		}
	}
	clientService := firstNonBlank(
		labels["parent.resource.service.name"],
		labels["parent_resource_service_name"],
		labels["client"],
		labels["client_service"],
	)
	serverService := firstNonBlank(
		labels["resource.service.name"],
		labels["resource_service_name"],
		labels["server"],
		labels["server_service"],
	)
	if clientService == "" || serverService == "" {
		return serviceGraphEdgeKey{}, false
	}
	return serviceGraphEdgeKey{
		ClientService: clientService,
		ServerService: serverService,
		ClientNamespace: firstNonBlank(
			labels["parent.resource.service.namespace"],
			labels["parent_resource_service_namespace"],
			labels["parent.resource.k8s.namespace.name"],
			labels["parent_resource_k8s_namespace_name"],
			labels["client_namespace"],
		),
		ServerNamespace: firstNonBlank(
			labels["resource.service.namespace"],
			labels["resource_service_namespace"],
			labels["resource.k8s.namespace.name"],
			labels["resource_k8s_namespace_name"],
			labels["server_namespace"],
		),
		ConnectionType: firstNonBlank(
			labels["connection_type"],
			labels["span.kind"],
			labels["span_kind"],
		),
	}, true
}

func decodePromLabels(raw json.RawMessage) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]string
	if err := json.Unmarshal(raw, &obj); err == nil {
		if len(obj) == 0 {
			return nil
		}
		return obj
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return parsePromLabelsString(text)
	}
	return nil
}

func parsePromLabelsString(raw string) map[string]string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return nil
	}
	out := map[string]string{}
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			break
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 {
			break
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		val, next := scanPromLabelValue(s, i)
		i = next
		if key != "" && val != "" {
			out[key] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func scanPromLabelValue(s string, start int) (string, int) {
	if s[start] != '"' {
		i := start
		for i < len(s) && s[i] != ',' {
			i++
		}
		return strings.TrimSpace(s[start:i]), i
	}
	i := start + 1
	escaped := false
	for i < len(s) {
		if escaped {
			escaped = false
			i++
			continue
		}
		if s[i] == '\\' {
			escaped = true
			i++
			continue
		}
		if s[i] == '"' {
			i++
			break
		}
		i++
	}
	quoted := s[start:i]
	if unquoted, err := strconv.Unquote(quoted); err == nil {
		return strings.TrimSpace(unquoted), i
	}
	return strings.TrimSpace(strings.Trim(quoted, `"`)), i
}

func decodeTraceQLLabelValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return strings.TrimSpace(plain)
	}
	var otlp struct {
		StringValue string `json:"stringValue"`
	}
	if err := json.Unmarshal(raw, &otlp); err == nil {
		return strings.TrimSpace(otlp.StringValue)
	}
	return ""
}

func extractSeriesValue(series traceQLMetricSeries) (float64, time.Time, bool) {
	if series.Value != nil {
		return *series.Value, time.Time{}, true
	}
	for i := len(series.Samples) - 1; i >= 0; i-- {
		sample := series.Samples[i]
		if sample.Value == nil {
			continue
		}
		if math.IsNaN(*sample.Value) || math.IsInf(*sample.Value, 0) {
			continue
		}
		return *sample.Value, parseSampleTimestampMs(sample.TimestampMs), true
	}
	return 0, time.Time{}, false
}

func parseSampleTimestampMs(raw json.RawMessage) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	var num int64
	if err := json.Unmarshal(raw, &num); err == nil && num > 0 {
		return time.UnixMilli(num).UTC()
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(text), 10, 64); parseErr == nil && parsed > 0 {
			return time.UnixMilli(parsed).UTC()
		}
	}
	return time.Time{}
}

func updateLatestSample(latest *time.Time, candidate time.Time) {
	if candidate.IsZero() {
		return
	}
	if latest.IsZero() || candidate.After(*latest) {
		*latest = candidate
	}
}

func sortedServiceGraphEdges(edges map[serviceGraphEdgeKey]*ServiceGraphEdge) []ServiceGraphEdge {
	out := make([]ServiceGraphEdge, 0, len(edges))
	for _, edge := range edges {
		out = append(out, *edge)
	}
	slices.SortFunc(out, func(a, b ServiceGraphEdge) int {
		if c := cmp.Compare(a.ClientService, b.ClientService); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ServerService, b.ServerService); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ClientNamespace, b.ClientNamespace); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ServerNamespace, b.ServerNamespace); c != 0 {
			return c
		}
		return cmp.Compare(a.ConnectionType, b.ConnectionType)
	})
	return out
}

func validNonNegativeFloat(v float64) (float64, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func validNonNegativeFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	valid, ok := validNonNegativeFloat(*v)
	if !ok {
		return nil
	}
	return float64Ptr(valid)
}

func validNonNegativeInt64Ptr(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	return int64Ptr(*v)
}

func rateToCount(rate float64, windowSeconds int64) (int64, bool) {
	if windowSeconds <= 0 {
		return 0, false
	}
	total := math.Round(rate * float64(windowSeconds))
	if math.IsNaN(total) || math.IsInf(total, 0) || total < 0 || total >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(total), true
}

func float64Ptr(v float64) *float64 { return &v }
func int64Ptr(v int64) *int64       { return &v }

// NewServiceGraphEdgeEnvelope converts one bounded live service-to-service
// call edge into an observability.service_graph_edge fact. Invalid numeric
// values (NaN, Inf, negative, or non-positive window_seconds) are omitted so
// every emitted fact satisfies factschema v1 validation.
func NewServiceGraphEdgeEnvelope(ctx EnvelopeContext, edge ServiceGraphEdge) (collector.Fact, error) {
	if err := validateEnvelopeContext(ctx); err != nil {
		return collector.Fact{}, err
	}
	clientService := strings.TrimSpace(edge.ClientService)
	if clientService == "" {
		return collector.Fact{}, fmt.Errorf("tempo service_graph_edge client_service must not be blank")
	}
	serverService := strings.TrimSpace(edge.ServerService)
	if serverService == "" {
		return collector.Fact{}, fmt.Errorf("tempo service_graph_edge server_service must not be blank")
	}
	clientNamespace := strings.TrimSpace(edge.ClientNamespace)
	serverNamespace := strings.TrimSpace(edge.ServerNamespace)
	connectionType := strings.TrimSpace(edge.ConnectionType)

	var windowPtr *int64
	if edge.WindowSeconds > 0 {
		windowPtr = int64Ptr(edge.WindowSeconds)
	}
	observedAtStr := normalizedObservedAt(ctx.ObservedAt).Format(time.RFC3339Nano)

	payload := basePayload(ctx, OutcomeObserved, FreshnessCurrent)
	setRedactionState(payload)
	if err := mergeContractPayload(payload, func() (map[string]any, error) {
		return factschema.EncodeObservabilityServiceGraphEdge(observabilityv1.ServiceGraphEdge{
			SourceInstanceID: ctx.SourceInstanceID,
			ClientService:    clientService,
			ServerService:    serverService,
			Provider:         stringPtr(SourceKindTempo),
			ClientNamespace:  optionalStringPtr(clientNamespace),
			ServerNamespace:  optionalStringPtr(serverNamespace),
			ConnectionType:   optionalStringPtr(connectionType),
			RequestRate:      validNonNegativeFloatPtr(edge.RequestRate),
			ErrorRate:        validNonNegativeFloatPtr(edge.ErrorRate),
			RequestCount:     validNonNegativeInt64Ptr(edge.RequestCount),
			ErrorCount:       validNonNegativeInt64Ptr(edge.ErrorCount),
			P95LatencyMs:     validNonNegativeFloatPtr(edge.P95LatencyMs),
			WindowSeconds:    windowPtr,
			ObservedAt:       stringPtr(observedAtStr),
		})
	}); err != nil {
		return collector.Fact{}, err
	}

	stableKey := stableFactKey(KindServiceGraphEdge, ctx.GenerationID, map[string]any{
		"source_instance_id": ctx.SourceInstanceID,
		"scope_id":           ctx.ScopeID,
		"client_service":     clientService,
		"server_service":     serverService,
		"client_namespace":   clientNamespace,
		"server_namespace":   serverNamespace,
		"connection_type":    connectionType,
	})
	recordID := clientService + "->" + serverService
	return observabilityFact(ctx, KindServiceGraphEdge, stableKey, payload, recordID), nil
}
