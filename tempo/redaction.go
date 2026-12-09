// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	observabilityv1 "github.com/eshu-hq/eshu-sdk/factschema/observability/v1"
)

const fingerprintPrefix = "sha256:"

// sensitiveQueryTokens identifies query parameter key substrings that may carry
// credentials or tenant secrets and must never appear in persisted SourceRef
// URIs or sanitized URLs.
var sensitiveQueryTokens = []string{
	"token",
	"secret",
	"pass",
	"pwd",
	"key",
	"auth",
	"cred",
	"bearer",
	"jwt",
	"session",
	"cookie",
	"sig",
	"tenant",
	"orgid",
}

// fingerprint returns the standardized sha256-prefixed hex digest for one raw
// value. An empty or blank input yields no fingerprint.
func fingerprint(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return fingerprintPrefix + hex.EncodeToString(sum[:])
}

func fingerprintJoined(values ...string) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fingerprint(strings.Join(parts, "\x00"))
}

// sanitizeURI removes userinfo credentials, sensitive query parameters, and
// fragments from a Tempo endpoint URL before it enters SourceRef.URI or
// SourceInstance.SanitizedURL. Unparseable URLs fail safe to empty string.
func sanitizeURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	parsed.User = nil
	parsed.Fragment = ""
	parsed.RawFragment = ""
	if parsed.RawQuery != "" {
		query := parsed.Query()
		for key := range query {
			if isSensitiveQueryKey(key) {
				query.Del(key)
			}
		}
		parsed.RawQuery = query.Encode()
	}
	return parsed.String()
}

func isSensitiveQueryKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, token := range sensitiveQueryTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func cleanStringSlice(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}

func cleanStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		cleanKey := strings.TrimSpace(key)
		cleanValue := strings.TrimSpace(value)
		if cleanKey == "" || cleanValue == "" {
			continue
		}
		out[cleanKey] = cleanValue
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanLabelValueSets(sets []observabilityv1.LabelValueSet) []observabilityv1.LabelValueSet {
	if len(sets) == 0 {
		return nil
	}
	merged := make(map[string][]string, len(sets))
	for _, set := range sets {
		name := strings.TrimSpace(set.Name)
		if name == "" {
			continue
		}
		merged[name] = append(merged[name], set.Values...)
	}
	if len(merged) == 0 {
		return nil
	}
	out := make([]observabilityv1.LabelValueSet, 0, len(merged))
	for name, values := range merged {
		out = append(out, observabilityv1.LabelValueSet{
			Name:   name,
			Values: cleanStringSlice(values),
		})
	}
	slices.SortFunc(out, func(a, b observabilityv1.LabelValueSet) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

func sortedKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	sort.Strings(out)
	return out
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func normalizedObservedAt(value time.Time) time.Time {
	if value.IsZero() {
		return time.Now().UTC()
	}
	return value.UTC()
}

func setStringSlice(payload map[string]any, key string, values []string) {
	cleaned := cleanStringSlice(values)
	if len(cleaned) > 0 {
		payload[key] = cleaned
	}
}

func setRedactionState(payload map[string]any) {
	payload["redaction_applied"] = true
	payload["redaction_policy_version"] = RedactionVersion
}
