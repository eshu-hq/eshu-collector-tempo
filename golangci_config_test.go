// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// golangciExclusionProblems returns every way raw breaks the zero-exclusion
// lint contract: .golangci.yml must parse as YAML and must not declare a
// linters.exclusions block (neither presets nor rules).
func golangciExclusionProblems(raw []byte) []string {
	var cfg struct {
		Linters struct {
			Exclusions *yaml.Node `yaml:"exclusions"`
		} `yaml:"linters"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return []string{".golangci.yml does not parse: " + err.Error()}
	}
	if cfg.Linters.Exclusions != nil {
		return []string{".golangci.yml declares linters.exclusions, want zero exclusions"}
	}
	return nil
}

// TestGolangCIConfigHasNoExclusions keeps the zero-exclusion contract (#27):
// .golangci.yml must not re-introduce exclusion presets or rules. The live
// config must pass; each mutant must fail.
func TestGolangCIConfigHasNoExclusions(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(".golangci.yml")
	if err != nil {
		t.Fatal(err)
	}
	if problems := golangciExclusionProblems(raw); len(problems) > 0 {
		t.Errorf(".golangci.yml breaks the zero-exclusion contract:\n%s", strings.Join(problems, "\n"))
	}

	good := string(raw)
	for name, mutate := range map[string]func(string) string{
		"re-introduces exclusion presets": func(s string) string {
			return strings.Replace(s, "    - errcheck", "    - errcheck\n  exclusions:\n    presets:\n      - std-error-handling", 1)
		},
		"re-introduces exclusion rules": func(s string) string {
			return strings.Replace(s, "    - errcheck", "    - errcheck\n  exclusions:\n    rules:\n      - linters: [errcheck]", 1)
		},
		"re-introduces empty exclusions block": func(s string) string {
			return strings.Replace(s, "    - errcheck", "    - errcheck\n  exclusions: {}", 1)
		},
	} {
		mutated := mutate(good)
		if mutated == good {
			t.Fatalf("%s: the mutation did not change .golangci.yml", name)
		}
		if len(golangciExclusionProblems([]byte(mutated))) == 0 {
			t.Errorf("%s: the gate accepted an exclusion violation", name)
		}
	}
}
