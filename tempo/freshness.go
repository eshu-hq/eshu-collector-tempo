// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"hash"
	"slices"
	"strings"

	"github.com/eshu-hq/eshu-sdk/collector"
)

const (
	freshnessHintDomain = "tempo_observed_metadata:v1"
	freshnessHintPrefix = "sha256:"
)

type canonicalFreshnessFact struct {
	Kind             string                `json:"kind"`
	SchemaVersion    string                `json:"schema_version"`
	StableIdentity   string                `json:"stable_identity"`
	SourceConfidence string                `json:"source_confidence"`
	Tombstone        bool                  `json:"tombstone"`
	SourceSystem     string                `json:"source_system"`
	ScopeID          string                `json:"scope_id"`
	URI              string                `json:"uri"`
	RecordID         string                `json:"record_id"`
	Payload          map[string]any        `json:"payload"`
	Redactions       []collector.Redaction `json:"redactions,omitempty"`
}

// contentDigestFreshnessHint returns a deterministic SHA-256 content digest
// ("sha256:<hex>") over the sorted emitted facts. Per-run generation IDs and
// wall-clock observation timestamps are excluded so identical Tempo metadata
// produces the same FreshnessHint across scheduled runs, while any change to
// observed metadata changes the digest.
func contentDigestFreshnessHint(facts []collector.Fact) string {
	entries := make([][]byte, len(facts))
	for i, fact := range facts {
		entries[i] = canonicalFactBytes(fact)
	}
	slices.SortFunc(entries, bytes.Compare)

	hasher := sha256.New()
	writeFreshnessBytes(hasher, []byte(freshnessHintDomain))
	var countBuf [8]byte
	binary.BigEndian.PutUint64(countBuf[:], uint64(len(entries)))
	_, _ = hasher.Write(countBuf[:])
	for _, entry := range entries {
		writeFreshnessBytes(hasher, entry)
	}
	return freshnessHintPrefix + hex.EncodeToString(hasher.Sum(nil))
}

func canonicalFactBytes(fact collector.Fact) []byte {
	canonical := canonicalFreshnessFact{
		Kind:             fact.Kind,
		SchemaVersion:    fact.SchemaVersion,
		StableIdentity:   stableKeyWithoutGeneration(fact.Kind, fact.SourceRef.GenerationID, fact.StableKey),
		SourceConfidence: string(fact.SourceConfidence),
		Tombstone:        fact.Tombstone,
		SourceSystem:     fact.SourceRef.SourceSystem,
		ScopeID:          fact.SourceRef.ScopeID,
		URI:              fact.SourceRef.URI,
		RecordID:         fact.SourceRef.RecordID,
		Payload:          canonicalFreshnessPayload(fact.Payload),
		Redactions:       canonicalFreshnessRedactions(fact.Redactions),
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		fallback := canonical
		fallback.Payload = map[string]any{"_unmarshalable_payload": true}
		if fallbackEncoded, fbErr := json.Marshal(fallback); fbErr == nil {
			return fallbackEncoded
		}
		return []byte(canonical.Kind + ":" + canonical.SchemaVersion + ":" + canonical.StableIdentity)
	}
	return encoded
}

func stableKeyWithoutGeneration(kind, generationID, stableKey string) string {
	if generationID != "" {
		prefix := kind + ":" + generationID + ":"
		if trimmed, ok := strings.CutPrefix(stableKey, prefix); ok {
			return trimmed
		}
	}
	return stableKey
}

func canonicalFreshnessPayload(payload map[string]any) map[string]any {
	filtered := make(map[string]any, len(payload))
	for key, value := range payload {
		if key == "observed_at" || key == "generation_id" {
			continue
		}
		filtered[key] = value
	}
	return filtered
}

func canonicalFreshnessRedactions(redactions []collector.Redaction) []collector.Redaction {
	if len(redactions) == 0 {
		return nil
	}
	sorted := slices.Clone(redactions)
	slices.SortFunc(sorted, func(a, b collector.Redaction) int {
		if c := cmp.Compare(a.Field, b.Field); c != 0 {
			return c
		}
		return cmp.Compare(a.Reason, b.Reason)
	})
	return sorted
}

func writeFreshnessBytes(hasher hash.Hash, value []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = hasher.Write(length[:])
	_, _ = hasher.Write(value)
}
