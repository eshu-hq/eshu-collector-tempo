// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

const (
	metricsQueryEndpoint      = "/api/metrics/query"
	metricsQueryRangeEndpoint = "/api/metrics/query_range"

	serviceGraphRequestRateQuery = `{ kind = server } | rate() by (parent.resource.service.name, resource.service.name, parent.resource.service.namespace, resource.service.namespace)`
	serviceGraphErrorRateQuery   = `{ kind = server && status = error } | rate() by (parent.resource.service.name, resource.service.name, parent.resource.service.namespace, resource.service.namespace)`
	serviceGraphP95LatencyQuery  = `{ kind = server } | quantile_over_time(duration, 0.95) by (parent.resource.service.name, resource.service.name, parent.resource.service.namespace, resource.service.namespace)`
)

type traceQLMetricsResponse struct {
	Series []traceQLMetricSeries `json:"series"`
}

type traceQLMetricSeries struct {
	Labels     []traceQLLabel  `json:"labels"`
	PromLabels json.RawMessage `json:"promLabels"`
	Value      *float64        `json:"value"`
	Samples    []traceQLSample `json:"samples"`
}

type traceQLLabel struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type traceQLSample struct {
	TimestampMs json.RawMessage `json:"timestampMs"`
	Value       *float64        `json:"value"`
}

type serviceGraphEdgeKey struct {
	ClientService   string
	ServerService   string
	ClientNamespace string
	ServerNamespace string
	ConnectionType  string
}

type metricsQueryOutcome int

const (
	metricsQueryOK metricsQueryOutcome = iota
	metricsQueryTryRange
	metricsQueryDegraded
)

func (c HTTPClient) collectServiceGraph(
	ctx context.Context,
	target TargetConfig,
	result *CollectionResult,
) error {
	if !target.ServiceGraphEnabled {
		return nil
	}
	endpoint := metricsQueryEndpoint
	reqResp, outcome, err := c.fetchMetricsQuery(ctx, target, endpoint, serviceGraphRequestRateQuery, true, result)
	if err != nil {
		return err
	}
	if outcome == metricsQueryTryRange {
		endpoint = metricsQueryRangeEndpoint
		reqResp, outcome, err = c.fetchMetricsQuery(ctx, target, endpoint, serviceGraphRequestRateQuery, false, result)
		if err != nil {
			return err
		}
		if outcome != metricsQueryOK {
			return nil
		}
	} else if outcome != metricsQueryOK {
		return nil
	}

	windowSeconds := serviceGraphWindowSeconds(target.Lookback)
	edgesByKey := map[serviceGraphEdgeKey]*ServiceGraphEdge{}
	var latestSample time.Time

	applyRequestSeries(reqResp, windowSeconds, edgesByKey, &latestSample)
	if len(edgesByKey) == 0 {
		return nil
	}

	errResp, errOutcome, err := c.fetchMetricsQuery(ctx, target, endpoint, serviceGraphErrorRateQuery, false, result)
	if err != nil {
		return err
	}
	if errOutcome == metricsQueryOK {
		applyErrorSeries(errResp, windowSeconds, edgesByKey, &latestSample)
	}

	latResp, latOutcome, err := c.fetchMetricsQuery(ctx, target, endpoint, serviceGraphP95LatencyQuery, false, result)
	if err != nil {
		return err
	}
	if latOutcome == metricsQueryOK {
		applyLatencySeries(latResp, edgesByKey, &latestSample)
	}

	edges := sortedServiceGraphEdges(edgesByKey)
	limit := normalizedResourceLimit(target.ResourceLimit)
	if len(edges) > limit {
		edges = edges[:limit]
		result.Stats.Truncated = true
		result.Stats.Partial = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassServiceGraphEdge,
			ResourceID:    "service_graph",
			Reason:        WarningTruncated,
		})
	}
	result.ServiceGraphEdges = edges

	if target.StaleAfter > 0 && !latestSample.IsZero() && result.ObservedAt.Sub(latestSample) > target.StaleAfter {
		result.Stats.Stale++
		result.Stats.Partial = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassServiceGraphEdge,
			ResourceID:    "service_graph",
			Reason:        WarningStale,
		})
	}
	return nil
}

func (c HTTPClient) fetchMetricsQuery(
	ctx context.Context,
	target TargetConfig,
	endpoint string,
	traceQL string,
	allowRangeFallback bool,
	result *CollectionResult,
) (traceQLMetricsResponse, metricsQueryOutcome, error) {
	query := queryRange(result.ObservedAt, target.Lookback)
	query.Set("q", traceQL)
	if endpoint == metricsQueryRangeEndpoint {
		step := effectiveLookback(target.Lookback) / 10
		if step < time.Second {
			step = time.Second
		}
		query.Set("step", strconv.FormatInt(int64(step/time.Second), 10)+"s")
	}

	var response traceQLMetricsResponse
	var statusCode int
	err := transport.DoJSON(ctx, transport.JSONRequest{
		Provider:    "tempo",
		Method:      http.MethodGet,
		BaseURL:     c.baseURL,
		PathPrefix:  target.PathPrefix,
		Endpoint:    endpoint,
		Operation:   tempoOperationForEndpoint(endpoint),
		Query:       query,
		Out:         &response,
		Client:      c.httpClient,
		MaxRetries:  maxHTTPRetries,
		RetryStatus: shouldRetryTempoStatus,
		Headers: func(req *http.Request) {
			applyTempoHeaders(req, target)
		},
		OnRetry: func(resp *http.Response, _ int) {
			if resp.StatusCode == http.StatusTooManyRequests {
				result.Stats.RateLimits++
			}
			result.Stats.Retries++
		},
		StatusError: func(resp *http.Response) error {
			statusCode = resp.StatusCode
			switch resp.StatusCode {
			case http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
				return transport.ErrStatusHandled
			case http.StatusForbidden, http.StatusUnauthorized:
				result.Warnings = append(result.Warnings, Warning{
					ResourceClass: ResourceClassServiceGraphEdge,
					ResourceID:    "endpoint:" + endpoint,
					Reason:        WarningPermissionHidden,
				})
				result.Stats.Partial = true
				return transport.ErrStatusHandled
			case http.StatusTooManyRequests:
				result.Stats.RateLimits++
				result.Warnings = append(result.Warnings, Warning{
					ResourceClass: ResourceClassServiceGraphEdge,
					ResourceID:    "endpoint:" + endpoint,
					Reason:        WarningRateLimited,
				})
				result.Stats.Partial = true
				return transport.ErrStatusHandled
			default:
				return ProviderHTTPError{Provider: "tempo", StatusCode: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
			}
		},
	})
	if errors.Is(err, transport.ErrStatusHandled) {
		switch statusCode {
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			if allowRangeFallback && endpoint == metricsQueryEndpoint {
				return traceQLMetricsResponse{}, metricsQueryTryRange, nil
			}
			recordMetricsUnsupported(result, endpoint)
			return traceQLMetricsResponse{}, metricsQueryDegraded, nil
		case http.StatusBadRequest, http.StatusNotImplemented:
			recordMetricsUnsupported(result, endpoint)
			return traceQLMetricsResponse{}, metricsQueryDegraded, nil
		default:
			return traceQLMetricsResponse{}, metricsQueryDegraded, nil
		}
	}
	if err != nil {
		return traceQLMetricsResponse{}, metricsQueryDegraded, err
	}
	result.Stats.PagesFetched++
	return response, metricsQueryOK, nil
}

func recordMetricsUnsupported(result *CollectionResult, endpoint string) {
	result.Warnings = append(result.Warnings, Warning{
		ResourceClass: ResourceClassServiceGraphEdge,
		ResourceID:    "endpoint:" + endpoint,
		Reason:        WarningUnsupported,
	})
	result.Stats.Partial = true
}

func serviceGraphWindowSeconds(lookback time.Duration) int64 {
	seconds := int64(effectiveLookback(lookback) / time.Second)
	if seconds <= 0 {
		return int64(defaultLookback / time.Second)
	}
	return seconds
}
