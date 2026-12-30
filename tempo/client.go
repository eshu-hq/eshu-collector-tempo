// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/eshu-hq/eshu-sdk/collector/transport"
)

const (
	defaultHTTPTimeout   = 30 * time.Second
	defaultResourceLimit = 100
	defaultTagValueLimit = 20
	defaultLookback      = time.Hour
	maxResourceLimit     = 10000
	maxTagValueLimit     = 1000
	maxHTTPRetries       = 2
	echoEndpoint         = "/api/echo"
	tagsEndpoint         = "/api/v2/search/tags"
	tagValuesPrefix      = "/api/v2/search/tag/"
)

// HTTPClient reads bounded Tempo metadata through REST APIs.
type HTTPClient struct {
	baseURL    *url.URL
	httpClient HTTPDoer
	now        func() time.Time
}

// NewHTTPClient builds a bounded Tempo REST client.
func NewHTTPClient(config HTTPClientConfig) (HTTPClient, error) {
	base, err := transport.ParseBaseURL("tempo", config.BaseURL)
	if err != nil {
		return HTTPClient{}, err
	}
	// Credentials and tenant headers travel on requests, so cleartext HTTP is
	// allowed only to a loopback host (a local test double or a sidecar proxy).
	if base.Scheme == "http" && !isLoopbackHost(base.Hostname()) {
		return HTTPClient{}, fmt.Errorf("tempo base_url must use https unless the host is loopback")
	}
	client := config.Client
	if client == nil {
		// NoRedirect refuses 3xx so a provider cannot forward the
		// Authorization or X-Scope-OrgID headers to an unconfigured host.
		client = transport.NoRedirectHTTPClient(defaultHTTPTimeout)
	}
	now := config.Now
	if now == nil {
		now = time.Now
	}
	return HTTPClient{baseURL: base, httpClient: client, now: now}, nil
}

func (c HTTPClient) currentTime() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CollectObservedMetadata fetches Tempo structural tag metadata and optional
// TraceQL service-graph metrics without ever fetching raw trace spans, trace
// retrieval payloads, raw trace IDs, arbitrary attributes, tenant IDs, or
// provider response bodies.
func (c HTTPClient) CollectObservedMetadata(ctx context.Context, target TargetConfig) (CollectionResult, error) {
	observedAt := c.currentTime()
	result := CollectionResult{
		Source: SourceInstance{
			Provider:         ProviderTempo,
			SourceInstanceID: strings.TrimSpace(target.InstanceID),
		},
		ObservedAt: observedAt,
	}
	if tenant := strings.TrimSpace(target.TenantID); tenant != "" {
		result.Source.TenantPresent = true
		result.Source.TenantFingerprint = fingerprint(tenant)
		result.Source.TenantRedacted = true
	}
	if target.FreshnessProbeEnable {
		if err := c.collectEcho(ctx, target, &result); err != nil {
			return result, err
		}
	}
	catalog, tagsOK, err := c.collectTags(ctx, target, &result)
	if err != nil {
		return result, err
	}
	if tagsOK && len(catalog.Tags) == 0 && target.StaleAfter > 0 {
		result.Stats.Stale++
		result.Stats.Partial = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassTraceSignal,
			ResourceID:    firstNonBlank(target.InstanceID, "tags"),
			Reason:        WarningStale,
		})
	}
	if err := c.collectAllowedTagValues(ctx, target, catalog, &result); err != nil {
		return result, err
	}
	if err := c.collectServiceGraph(ctx, target, &result); err != nil {
		return result, err
	}
	result.Stats.Signals = len(result.Signals)
	result.Stats.ServiceGraphEdges = len(result.ServiceGraphEdges)
	result.Stats.Warnings = len(result.Warnings)
	return result, nil
}

func (c HTTPClient) collectEcho(ctx context.Context, target TargetConfig, result *CollectionResult) error {
	ok, err := c.do(ctx, target, echoEndpoint, nil, nil, result, ResourceClassTraceSignal, "endpoint:"+echoEndpoint)
	if err != nil || !ok {
		return err
	}
	result.Stats.PagesFetched++
	result.Signals = append(result.Signals, normalizeFreshnessProbe(target))
	return nil
}

func (c HTTPClient) collectTags(
	ctx context.Context,
	target TargetConfig,
	result *CollectionResult,
) (tagCatalog, bool, error) {
	var response tagSearchResponse
	limit := normalizedResourceLimit(target.ResourceLimit)
	query := withQueryLimit(queryRange(result.ObservedAt, target.Lookback), limit+1)
	ok, err := c.doJSON(ctx, target, tagsEndpoint, query, &response, result, ResourceClassTraceSignal, "endpoint:"+tagsEndpoint)
	if err != nil || !ok {
		return tagCatalog{}, false, err
	}
	result.Stats.PagesFetched++
	catalog := normalizeTagCatalog(response, target)
	if catalog.Truncated {
		result.Stats.Truncated = true
		result.Stats.Partial = true
		result.Warnings = append(result.Warnings, Warning{
			ResourceClass: ResourceClassTraceSignal,
			ResourceID:    "tags",
			Reason:        WarningTruncated,
		})
	}
	result.Signals = append(result.Signals, catalog.Signals...)
	return catalog, true, nil
}

func (c HTTPClient) collectAllowedTagValues(
	ctx context.Context,
	target TargetConfig,
	catalog tagCatalog,
	result *CollectionResult,
) error {
	toFetch := resolveTagsToFetch(target, catalog)
	limit := normalizedTagValueLimit(target.MaxTagValuesPerTag)
	for _, tag := range toFetch {
		var response tagValuesResponse
		endpoint := tagValuesPrefix + url.PathEscape(tag.QueryName) + "/values"
		query := withQueryLimit(queryRange(result.ObservedAt, target.Lookback), limit+1)
		ok, err := c.doJSON(ctx, target, endpoint, query, &response, result, ResourceClassTraceSignal, "tag:"+tag.QueryName)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		result.Stats.PagesFetched++
		signal, truncated := normalizeTagValues(tag.QueryName, tag.Scope, response, target)
		if signal.ProviderObjectID == "" {
			continue
		}
		if signal.TagValueCount > limit {
			result.Stats.HighCardinalityRejected++
			result.Stats.Truncated = true
			result.Stats.Partial = true
			result.Warnings = append(result.Warnings,
				Warning{
					ResourceClass: ResourceClassTraceSignal,
					ResourceID:    "tag:" + tag.QueryName,
					Reason:        WarningHighCardinality,
				},
				Warning{
					ResourceClass: ResourceClassTraceSignal,
					ResourceID:    "tag:" + tag.QueryName,
					Reason:        WarningTruncated,
				},
			)
		} else {
			result.Stats.Redactions += len(signal.TagValueHashes)
			if truncated {
				result.Stats.Truncated = true
				result.Stats.Partial = true
				result.Warnings = append(result.Warnings, Warning{
					ResourceClass: ResourceClassTraceSignal,
					ResourceID:    "tag:" + tag.QueryName,
					Reason:        WarningTruncated,
				})
			}
		}
		result.Signals = append(result.Signals, signal)
	}
	return nil
}

func (c HTTPClient) doJSON(
	ctx context.Context,
	target TargetConfig,
	endpoint string,
	query url.Values,
	out any,
	result *CollectionResult,
	resourceClass string,
	resourceID string,
) (bool, error) {
	return c.do(ctx, target, endpoint, query, out, result, resourceClass, resourceID)
}

func (c HTTPClient) do(
	ctx context.Context,
	target TargetConfig,
	endpoint string,
	query url.Values,
	out any,
	result *CollectionResult,
	resourceClass string,
	resourceID string,
) (bool, error) {
	err := transport.DoJSON(ctx, transport.JSONRequest{
		Provider:    "tempo",
		Method:      http.MethodGet,
		BaseURL:     c.baseURL,
		PathPrefix:  target.PathPrefix,
		Endpoint:    endpoint,
		Operation:   tempoOperationForEndpoint(endpoint),
		Query:       query,
		Out:         out,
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
			ok, err := handleStatus(resp, result, resourceClass, resourceID)
			if err != nil {
				return err
			}
			if !ok {
				return transport.ErrStatusHandled
			}
			return nil
		},
	})
	if errors.Is(err, transport.ErrStatusHandled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func applyTempoHeaders(req *http.Request, target TargetConfig) {
	if token := strings.TrimSpace(target.Token); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if tenant := strings.TrimSpace(target.TenantID); tenant != "" {
		req.Header.Set("X-Scope-OrgID", tenant)
	}
}

func shouldRetryTempoStatus(statusCode int) bool {
	if statusCode == http.StatusNotImplemented {
		return false
	}
	return transport.ShouldRetryStatus(statusCode)
}

// tempoOperationForEndpoint maps a Tempo API endpoint to its bounded failure
// operation token. Tag-value paths carry the configured tag name, so
// the token is matched by exact endpoint or by prefix and /values suffix and
// never derived from the raw path: an unknown endpoint keeps a blank token
// and claim handling falls back to its stage operation.
func tempoOperationForEndpoint(endpoint string) string {
	switch endpoint {
	case echoEndpoint:
		return "probe_echo"
	case tagsEndpoint:
		return "list_tags"
	case metricsQueryEndpoint, metricsQueryRangeEndpoint:
		return "query_service_graph_metrics"
	default:
		if strings.HasPrefix(endpoint, tagValuesPrefix) && strings.HasSuffix(endpoint, "/values") {
			return "list_tag_values"
		}
		return ""
	}
}

func handleStatus(
	resp *http.Response,
	result *CollectionResult,
	resourceClass string,
	resourceID string,
) (bool, error) {
	warning := Warning{ResourceClass: resourceClass, ResourceID: resourceID, Reason: WarningPartial}
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusUnauthorized:
		warning.Reason = WarningPermissionHidden
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		warning.Reason = WarningUnsupported
	case http.StatusTooManyRequests:
		warning.Reason = WarningRateLimited
		result.Stats.RateLimits++
	default:
		return false, ProviderHTTPError{Provider: "tempo", StatusCode: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	result.Warnings = append(result.Warnings, warning)
	result.Stats.Partial = true
	return false, nil
}
