// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"cmp"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

type tagSearchResponse struct {
	Scopes   []tagScope `json:"scopes"`
	TagNames []string   `json:"tagNames"`
}

type tagScope struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
}

type tagValuesResponse struct {
	TagValues []tagValue `json:"tagValues"`
}

type tagValue struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type discoveredTag struct {
	Scope     string
	Name      string
	QueryName string
}

type tagCatalog struct {
	Signals   []TraceSignal
	Tags      []discoveredTag
	Truncated bool
}

// normalizeTagCatalog normalizes Tempo /api/v2/search/tags responses while
// preserving Tempo tag scopes (scopes[].name), deduplicating keys, and
// detecting truncation when discovered tag keys exceed target.ResourceLimit.
func normalizeTagCatalog(response tagSearchResponse, target TargetConfig) tagCatalog {
	byScope := map[string]map[string]struct{}{}
	addScopedTag := func(scopeName, rawTag string) {
		trimmed := strings.TrimSpace(rawTag)
		if trimmed == "" {
			return
		}
		scope := strings.TrimSpace(scopeName)
		if scope == "" {
			scope = tagScopeFromName(trimmed)
		}
		unscoped := unscopedTagNameForScope(trimmed, scope)
		if unscoped == "" {
			return
		}
		if _, ok := byScope[scope]; !ok {
			byScope[scope] = map[string]struct{}{}
		}
		byScope[scope][unscoped] = struct{}{}
	}

	for _, tag := range response.TagNames {
		addScopedTag("", tag)
	}
	for _, scope := range response.Scopes {
		for _, tag := range scope.Tags {
			addScopedTag(scope.Name, tag)
		}
	}
	if len(byScope) == 0 {
		return tagCatalog{}
	}

	scopes := orderedTagScopes(byScope)
	limit := normalizedResourceLimit(target.ResourceLimit)
	totalUnique := 0
	for _, scope := range scopes {
		totalUnique += len(byScope[scope])
	}
	truncated := totalUnique > limit

	remaining := limit
	signals := make([]TraceSignal, 0, len(scopes))
	tags := make([]discoveredTag, 0, min(totalUnique, limit))
	for _, scope := range scopes {
		if remaining <= 0 {
			break
		}
		keys := sortedKeys(byScope[scope])
		if len(keys) > remaining {
			keys = keys[:remaining]
		}
		remaining -= len(keys)
		for _, key := range keys {
			queryName := key
			if scope != "" && scope != "none" {
				queryName = scope + "." + key
			}
			tags = append(tags, discoveredTag{
				Scope:     scope,
				Name:      key,
				QueryName: queryName,
			})
		}
		identity := fingerprintJoined("tags", strings.Join(keys, ","))
		if scope != "" {
			identity = fingerprintJoined("tags", scope, strings.Join(keys, ","))
		}
		sig := TraceSignal{
			ProviderObjectID:   identity,
			SignalKind:         SignalKindTagSet,
			TagScope:           scope,
			TagKeys:            keys,
			DeclaredMatchState: declaredMatchState(target, identity),
			FreshnessState:     FreshnessCurrent,
			Outcome:            OutcomeObserved,
		}
		if target.ObservedOnlyHint && sig.DeclaredMatchState != MatchStateMatchedDeclared {
			sig.ManuallyCreated = true
		}
		signals = append(signals, sig)
	}
	return tagCatalog{
		Signals:   signals,
		Tags:      tags,
		Truncated: truncated,
	}
}

// orderedTagScopes orders scopes deterministically while prioritizing resource
// tags first so structural resource tags are preserved if ResourceLimit caps
// the response.
func orderedTagScopes(byScope map[string]map[string]struct{}) []string {
	scopes := make([]string, 0, len(byScope))
	for scope := range byScope {
		scopes = append(scopes, scope)
	}
	sort.Slice(scopes, func(i, j int) bool {
		if scopes[i] == "resource" && scopes[j] != "resource" {
			return true
		}
		if scopes[j] == "resource" && scopes[i] != "resource" {
			return false
		}
		return scopes[i] < scopes[j]
	})
	return scopes
}

func normalizeFreshnessProbe(target TargetConfig) TraceSignal {
	identity := fingerprintJoined("freshness_probe", firstNonBlank(target.InstanceID, target.ScopeID, ProviderTempo))
	out := TraceSignal{
		ProviderObjectID:   identity,
		SignalKind:         SignalKindFreshnessProbe,
		DeclaredMatchState: declaredMatchState(target, identity),
		FreshnessState:     FreshnessCurrent,
		Outcome:            OutcomeObserved,
	}
	if target.ObservedOnlyHint && out.DeclaredMatchState != MatchStateMatchedDeclared {
		out.ManuallyCreated = true
	}
	return out
}

func normalizeTagValues(
	tagName string,
	tagScope string,
	response tagValuesResponse,
	target TargetConfig,
) (TraceSignal, bool) {
	valueSet := map[string]struct{}{}
	for _, raw := range response.TagValues {
		if value := strings.TrimSpace(raw.Value); value != "" {
			valueSet[value] = struct{}{}
		}
	}
	plainValues := sortedKeys(valueSet)
	count := len(plainValues)
	if count == 0 {
		return TraceSignal{}, false
	}
	identity := fingerprintJoined("tag_values", tagName)
	if identity == "" {
		return TraceSignal{}, false
	}
	limit := normalizedTagValueLimit(target.MaxTagValuesPerTag)
	truncated := len(response.TagValues) > limit || count > limit
	scope := firstNonBlank(tagScope, tagScopeFromName(tagName))
	unscoped := unscopedTagNameForScope(tagName, scope)
	signal := TraceSignal{
		ProviderObjectID:   identity,
		SignalKind:         SignalKindTagValues,
		TagScope:           scope,
		TagName:            strings.TrimSpace(tagName),
		TagValueCount:      count,
		DeclaredMatchState: declaredMatchState(target, identity),
		FreshnessState:     FreshnessCurrent,
		Outcome:            OutcomeObserved,
	}
	if count <= limit {
		hashes := make([]string, 0, count)
		for _, value := range plainValues {
			if fp := fingerprint(value); fp != "" {
				hashes = append(hashes, fp)
			}
		}
		signal.TagValueHashes = cleanStringSlice(hashes)
		if isAllowedTag(unscoped, allowedTagSet(target)) {
			signal.DiscoveredTagValues = []observabilityv1.LabelValueSet{{
				Name:   unscoped,
				Values: plainValues,
			}}
			if len(plainValues) == 1 {
				signal.ResourceTags = map[string]string{unscoped: plainValues[0]}
				setTypedResourceTag(&signal, unscoped, plainValues[0])
			}
		}
	} else {
		signal.Outcome = OutcomeRejected
	}
	if target.ObservedOnlyHint && signal.DeclaredMatchState != MatchStateMatchedDeclared {
		signal.ManuallyCreated = true
	}
	return signal, truncated
}

func setTypedResourceTag(signal *TraceSignal, unscopedName, value string) {
	switch unscopedName {
	case "service.name":
		signal.ServiceName = value
	case "service.namespace":
		signal.ServiceNamespace = value
	case "deployment.environment":
		signal.DeploymentEnvironment = value
	case "k8s.namespace.name":
		signal.K8sNamespaceName = value
	case "k8s.deployment.name":
		signal.K8sDeploymentName = value
	case "k8s.cluster.name":
		signal.K8sClusterName = value
	}
}

func effectiveAllowedTags(target TargetConfig) []string {
	if len(target.AllowedTags) == 0 {
		return DefaultAllowedStructuralTags()
	}
	cleaned := make([]string, 0, len(target.AllowedTags))
	for _, tag := range target.AllowedTags {
		if unscoped := unscopedTagName(tag); unscoped != "" {
			cleaned = append(cleaned, unscoped)
		}
	}
	return cleanStringSlice(cleaned)
}

func allowedTagSet(target TargetConfig) map[string]struct{} {
	tags := effectiveAllowedTags(target)
	set := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		set[tag] = struct{}{}
	}
	return set
}

func isAllowedTag(tagName string, allowed map[string]struct{}) bool {
	_, ok := allowed[unscopedTagName(tagName)]
	return ok
}

// resolveTagsToFetch selects the bounded, strictly allowlisted set of tags to
// query via /api/v2/search/tag/{tag}/values. Non-allowlisted tags are never
// queried, even if explicitly listed in TagValueNames.
func resolveTagsToFetch(target TargetConfig, catalog tagCatalog) []discoveredTag {
	allowed := allowedTagSet(target)
	if len(allowed) == 0 || len(catalog.Tags) == 0 {
		return nil
	}

	discoveredByUnscoped := map[string]discoveredTag{}
	for _, item := range catalog.Tags {
		existing, exists := discoveredByUnscoped[item.Name]
		if !exists || (existing.Scope != "resource" && item.Scope == "resource") {
			discoveredByUnscoped[item.Name] = item
		}
	}

	var out []discoveredTag
	seen := map[string]struct{}{}
	add := func(item discoveredTag) {
		if _, exists := seen[item.QueryName]; exists {
			return
		}
		seen[item.QueryName] = struct{}{}
		out = append(out, item)
	}

	if configured := cleanStringSlice(target.TagValueNames); len(configured) > 0 {
		for _, rawName := range configured {
			unscoped := unscopedTagName(rawName)
			if _, ok := allowed[unscoped]; !ok {
				continue
			}
			discovered, exists := discoveredByUnscoped[unscoped]
			if !exists {
				continue
			}
			// An unscoped entry (spelled like the allowlist) fetches the
			// scope-qualified name the catalog proved exists; an explicitly
			// scoped entry keeps the operator's scope.
			scope := discovered.Scope
			queryName := discovered.QueryName
			if explicitScope := tagScopeFromName(rawName); explicitScope != "" {
				scope = explicitScope
				queryName = rawName
			}
			add(discoveredTag{
				Scope:     scope,
				Name:      unscoped,
				QueryName: queryName,
			})
		}
	} else {
		for _, unscoped := range effectiveAllowedTags(target) {
			discovered, exists := discoveredByUnscoped[unscoped]
			if !exists {
				continue
			}
			add(discovered)
		}
	}

	slices.SortFunc(out, func(a, b discoveredTag) int {
		return cmp.Compare(a.QueryName, b.QueryName)
	})
	return out
}

func tagAvailable(tagName string, available []string) bool {
	want := unscopedTagName(tagName)
	for _, availableTag := range available {
		if unscopedTagName(availableTag) == want {
			return true
		}
	}
	return false
}

func unscopedTagNameForScope(tagName, scope string) string {
	tagName = strings.TrimPrefix(strings.TrimSpace(tagName), ".")
	scope = strings.TrimSpace(scope)
	if scope != "" {
		if prefix := scope + "."; strings.HasPrefix(tagName, prefix) {
			return strings.TrimPrefix(tagName, prefix)
		}
	}
	return unscopedTagName(tagName)
}

func unscopedTagName(tagName string) string {
	tagName = strings.TrimPrefix(strings.TrimSpace(tagName), ".")
	for _, prefix := range []string{"resource.", "span.", "intrinsic.", "event.", "link.", "instrumentation."} {
		if strings.HasPrefix(tagName, prefix) {
			return strings.TrimPrefix(tagName, prefix)
		}
	}
	return tagName
}

func tagScopeFromName(tagName string) string {
	tagName = strings.TrimPrefix(strings.TrimSpace(tagName), ".")
	if index := strings.Index(tagName, "."); index > 0 {
		scope := tagName[:index]
		switch scope {
		case "resource", "span", "intrinsic", "event", "link", "instrumentation":
			return scope
		}
	}
	return ""
}

func effectiveLookback(lookback time.Duration) time.Duration {
	if lookback <= 0 {
		return defaultLookback
	}
	return lookback
}

func queryRange(observedAt time.Time, lookback time.Duration) url.Values {
	query := url.Values{}
	if observedAt.IsZero() {
		return query
	}
	end := observedAt.UTC()
	query.Set("start", strconv.FormatInt(end.Add(-effectiveLookback(lookback)).Unix(), 10))
	query.Set("end", strconv.FormatInt(end.Unix(), 10))
	return query
}

func withQueryLimit(query url.Values, limit int) url.Values {
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	return query
}

func declaredMatchState(target TargetConfig, id string) string {
	if _, ok := target.DeclaredIDs[strings.TrimSpace(id)]; ok {
		return MatchStateMatchedDeclared
	}
	return MatchStateNotCompared
}

func normalizedResourceLimit(value int) int {
	switch {
	case value <= 0:
		return defaultResourceLimit
	case value > maxResourceLimit:
		return maxResourceLimit
	default:
		return value
	}
}

func normalizedTagValueLimit(value int) int {
	switch {
	case value <= 0:
		return defaultTagValueLimit
	case value > maxTagValueLimit:
		return maxTagValueLimit
	default:
		return value
	}
}
