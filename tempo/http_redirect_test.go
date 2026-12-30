// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package tempo

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// TestDefaultHTTPClientDoesNotFollowRedirects proves the default
// (nil-injected) HTTP client refuses redirects, so a provider 302/307
// cannot forward the Authorization or X-Scope-OrgID headers to a host the
// operator did not configure.
func TestDefaultHTTPClientDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var redirectorHits, targetHits int
			var redirectorAuth, redirectorTenant string
			var leakedAuth, leakedTenant []string
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				targetHits++
				if v := r.Header.Get("Authorization"); v != "" {
					leakedAuth = append(leakedAuth, v)
				}
				if v := r.Header.Get("X-Scope-OrgID"); v != "" {
					leakedTenant = append(leakedTenant, v)
				}
				mu.Unlock()
				writeJSON(t, w, map[string]any{
					"scopes": []map[string]any{{"name": "resource", "tags": []string{"service.name"}}},
				})
			}))
			defer target.Close()

			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				redirectorHits++
				redirectorAuth = r.Header.Get("Authorization")
				redirectorTenant = r.Header.Get("X-Scope-OrgID")
				mu.Unlock()
				http.Redirect(w, r, target.URL+r.URL.RequestURI(), status)
			}))
			defer redirector.Close()

			const (
				testToken  = "test-token"
				testTenant = "test-tenant"
			)

			// Nil Client exercises the production default in NewHTTPClient.
			client, err := NewHTTPClient(HTTPClientConfig{BaseURL: redirector.URL})
			if err != nil {
				t.Fatalf("NewHTTPClient() error = %v, want nil", err)
			}
			_, err = client.CollectObservedMetadata(t.Context(), TargetConfig{
				ScopeID:    "tempo-prod",
				InstanceID: "tempo-main",
				BaseURL:    redirector.URL,
				Token:      testToken,
				TenantID:   testTenant,
			})
			var httpErr ProviderHTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
				t.Fatalf("CollectObservedMetadata() error = %v, want ProviderHTTPError with status %d", err, status)
			}

			mu.Lock()
			defer mu.Unlock()
			if redirectorHits != 1 {
				t.Fatalf("redirector received %d requests, want 1", redirectorHits)
			}
			wantAuth := "Bearer " + testToken
			if redirectorAuth != wantAuth {
				t.Fatalf("redirector Authorization = %q, want %q", redirectorAuth, wantAuth)
			}
			if redirectorTenant != testTenant {
				t.Fatalf("redirector X-Scope-OrgID = %q, want %q", redirectorTenant, testTenant)
			}
			if targetHits != 0 {
				t.Fatalf("redirect target received %d requests, want 0 (redirect must not be followed)", targetHits)
			}
			if len(leakedAuth) != 0 {
				t.Fatalf("redirect target received Authorization headers %v, want none", leakedAuth)
			}
			if len(leakedTenant) != 0 {
				t.Fatalf("redirect target received X-Scope-OrgID headers %v, want none", leakedTenant)
			}
		})
	}
}
