package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHTTPFetchDecodesV1EnvelopeAndCaches(t *testing.T) {
	updated := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	payload := indexV1{
		SchemaVersion: 1,
		GeneratedAt:   time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC),
		Skills: []Entry{{
			Name:          "demo",
			Source:        "owner/repo/skills/demo",
			Repo:          "owner/repo",
			Description:   "A demo skill",
			Tags:          []string{"demo"},
			Agents:        []string{"claude"},
			Stars:         420,
			RepoUpdatedAt: updated,
			License:       "Apache-2.0",
			Curated:       true,
		}},
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("ETag", `"v1-abc"`)
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	cache := filepath.Join(t.TempDir(), "cache.json")
	h := &HTTP{URL: srv.URL, CachePath: cache}

	got, err := h.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(got) != 1 || got[0].Name != "demo" || got[0].Stars != 420 || !got[0].Curated || got[0].License != "Apache-2.0" {
		t.Errorf("Fetch = %+v, want full v1 entry", got)
	}
	if calls != 1 {
		t.Errorf("server called %d times, want 1", calls)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Errorf("cache file not written: %v", err)
	}
}

func TestHTTPFetchDecodesLegacyArrayForBackwardCompat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]Entry{{Name: "legacy", Source: "owner/legacy", Description: "Legacy array"}})
	}))
	defer srv.Close()

	h := &HTTP{URL: srv.URL}
	got, err := h.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(got) != 1 || got[0].Name != "legacy" {
		t.Errorf("Fetch = %+v, want legacy entry", got)
	}
}

func TestHTTPFetchRejectsUnsupportedSchemaVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"schema_version": 2, "skills": []}`))
	}))
	defer srv.Close()

	h := &HTTP{URL: srv.URL}
	_, err := h.Fetch(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unsupported registry schema_version 2") {
		t.Fatalf("Fetch err = %v, want unsupported schema_version error", err)
	}
}

func TestHTTPFetchUsesETagAndHandlesNotModified(t *testing.T) {
	calls := 0
	var gotIfNoneMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotIfNoneMatch = r.Header.Get("If-None-Match")
		if gotIfNoneMatch == `"etag-1"` {
			w.Header().Set("ETag", `"etag-1"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag-1"`)
		_ = json.NewEncoder(w).Encode(indexV1{
			SchemaVersion: 1,
			Skills:        []Entry{{Name: "demo", Source: "owner/demo", Description: "Demo"}},
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	cache := filepath.Join(t.TempDir(), "cache.json")
	h := &HTTP{
		URL:       srv.URL,
		CachePath: cache,
		TTL:       time.Hour,
		Now:       func() time.Time { return now },
	}

	if _, err := h.Fetch(context.Background()); err != nil {
		t.Fatalf("first Fetch: %v", err)
	}

	// Expire the TTL; second Fetch should send If-None-Match and get 304.
	now = now.Add(2 * time.Hour)
	got, err := h.Fetch(context.Background())
	if err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if gotIfNoneMatch != `"etag-1"` {
		t.Errorf("If-None-Match = %q, want %q", gotIfNoneMatch, `"etag-1"`)
	}
	if len(got) != 1 || got[0].Name != "demo" {
		t.Errorf("second Fetch = %+v, want cached demo entry", got)
	}

	// Third Fetch within the newly refreshed TTL should hit cache without calling server.
	now = now.Add(10 * time.Minute)
	if _, err := h.Fetch(context.Background()); err != nil {
		t.Fatalf("third Fetch: %v", err)
	}
	if calls != 2 {
		t.Errorf("server called %d times, want 2 (third fetch should use refreshed cache)", calls)
	}
}

func TestHTTPFetchUsesCacheWithinTTL(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cache := filepath.Join(t.TempDir(), "cache.json")
	writeCacheFixture(t, cache, cacheFile{
		URL:       srv.URL,
		FetchedAt: time.Now(),
		Entries:   []Entry{{Name: "cached", Source: "owner/repo"}},
	})

	h := &HTTP{URL: srv.URL, CachePath: cache, TTL: time.Hour}
	got, err := h.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(got) != 1 || got[0].Name != "cached" {
		t.Errorf("Fetch = %+v, want the cached entry", got)
	}
	if calls != 0 {
		t.Errorf("server called %d times, want 0 (should have used the cache)", calls)
	}
}

func TestHTTPFetchIgnoresCacheFromDifferentURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(indexV1{
			SchemaVersion: 1,
			Skills:        []Entry{{Name: "fresh", Source: "custom/fresh", Description: "From custom URL"}},
		})
	}))
	defer srv.Close()

	cache := filepath.Join(t.TempDir(), "cache.json")
	writeCacheFixture(t, cache, cacheFile{
		URL:       "https://other.example.com/v1/index.json",
		FetchedAt: time.Now(),
		Entries:   []Entry{{Name: "wrong", Source: "other/wrong"}},
	})

	h := &HTTP{URL: srv.URL, CachePath: cache, TTL: time.Hour}
	got, err := h.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(got) != 1 || got[0].Name != "fresh" {
		t.Errorf("Fetch = %+v, want fresh entry instead of mismatched URL cache", got)
	}
}

func TestHTTPFetchFallsBackToStaleCacheOnNetworkFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cache := filepath.Join(t.TempDir(), "cache.json")
	writeCacheFixture(t, cache, cacheFile{
		URL:       srv.URL,
		FetchedAt: time.Now().Add(-48 * time.Hour),
		Entries:   []Entry{{Name: "stale", Source: "owner/repo"}},
	})

	h := &HTTP{URL: srv.URL, CachePath: cache, TTL: time.Hour}
	got, err := h.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v, want a fallback to the stale cache instead of an error", err)
	}
	if len(got) != 1 || got[0].Name != "stale" {
		t.Errorf("Fetch = %+v, want the stale cached entry", got)
	}
}

func TestHTTPFetchErrorsWhenNoCacheAndNetworkFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	h := &HTTP{URL: srv.URL, CachePath: filepath.Join(t.TempDir(), "cache.json")}
	if _, err := h.Fetch(context.Background()); err == nil {
		t.Fatal("Fetch: want an error, got nil")
	}
}

func TestHTTPFetchWithoutCachePathAlwaysHitsNetwork(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(indexV1{SchemaVersion: 1, Skills: []Entry{{Name: "demo", Source: "owner/repo"}}})
	}))
	defer srv.Close()

	h := &HTTP{URL: srv.URL}
	if _, err := h.Fetch(context.Background()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if _, err := h.Fetch(context.Background()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if calls != 2 {
		t.Errorf("server called %d times, want 2 (no cache configured)", calls)
	}
}

func TestValidateURLRejectsUnsafeSchemes(t *testing.T) {
	cases := []struct {
		raw     string
		wantErr bool
	}{
		{"https://richardcase.github.io/satchel-registry/v1/index.json", false},
		{"http://127.0.0.1:8080/v1/index.json", false},
		{"file:///etc/passwd", true},
		{"ftp://example.com/index.json", true},
		{"/relative/path.json", true},
		{"https://", true},
		{"", true},
	}
	for _, tc := range cases {
		err := ValidateURL(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidateURL(%q) err = %v, wantErr = %v", tc.raw, err, tc.wantErr)
		}
	}
}

func TestCachePathForURLSeparatesDifferentCatalogues(t *testing.T) {
	p1 := CachePathForURL("/store", "https://a.example/v1/index.json")
	p2 := CachePathForURL("/store", "https://b.example/v1/index.json")
	if p1 == p2 {
		t.Errorf("different URLs mapped to same cache path %q", p1)
	}
	if filepath.Dir(p1) != filepath.Join("/store", "registry-cache") {
		t.Errorf("cache dir = %q, want /store/registry-cache", filepath.Dir(p1))
	}
}

// writeCacheFixture writes a cacheFile directly, bypassing HTTP.writeCache,
// so a test can set up a cache the code under test did not itself produce.
func writeCacheFixture(t *testing.T, path string, cf cacheFile) {
	t.Helper()
	blob, err := json.Marshal(cf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		t.Fatal(err)
	}
}
