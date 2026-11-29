// Package registry fetches a skill catalogue conforming to the Satchel
// Registry API v1 contract (docs/registry-api.md), with URL-scoped local
// caching and ETag revalidation so `satchel search` stays fast and keeps
// working offline.
package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// DefaultURL is where the skill catalogue is fetched from when no override is
// configured via --registry, SATCHEL_REGISTRY_URL, or config.toml.
const DefaultURL = "https://richardcase.github.io/satchel-registry/v1/index.json"

// DefaultTTL is how long a successful fetch is trusted before Fetch tries the
// network again.
const DefaultTTL = 24 * time.Hour

// SchemaVersion is the highest Satchel Registry API schema_version this client
// understands.
const SchemaVersion = 1

// maxResponseBytes caps catalogue responses at 16 MiB so a misconfigured or
// hostile custom registry URL cannot exhaust memory.
const maxResponseBytes = 16 << 20

// Entry is one skill in a Satchel Registry API v1 catalogue.
type Entry struct {
	// Name is the skill's display name, matched by search.
	Name string `json:"name"`
	// Source is a source.Parse-shaped string accepted directly by `satchel install`.
	Source string `json:"source"`
	// Repo is the canonical upstream repository (e.g. "owner/repo"), if known.
	Repo string `json:"repo,omitempty"`
	// Description is matched by search alongside Name and Tags.
	Description string `json:"description"`
	// Tags are free-form keywords, matched by search and --tag.
	Tags []string `json:"tags,omitempty"`
	// Agents lists which agents the skill declares support for. Empty means
	// unrestricted (compatible with all agents).
	Agents []string `json:"agents,omitempty"`
	// Stars is the upstream repository star count, if known.
	Stars int `json:"stars,omitempty"`
	// RepoUpdatedAt is when the upstream repository was last updated, if known.
	RepoUpdatedAt time.Time `json:"repo_updated_at,omitempty"`
	// License is the upstream repository's SPDX license identifier, if known.
	License string `json:"license,omitempty"`
	// Curated reports whether the entry comes from a curated source list.
	Curated bool `json:"curated,omitempty"`
}

// indexV1 is the top-level JSON envelope defined by docs/registry-api.md.
type indexV1 struct {
	SchemaVersion int       `json:"schema_version"`
	GeneratedAt   time.Time `json:"generated_at,omitempty"`
	Skills        []Entry   `json:"skills"`
}

// ValidateURL checks that raw is an http:// or https:// URL with a non-empty
// host, rejecting local-file schemes or malformed strings before any request
// is made.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid registry URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("invalid registry URL %q: scheme must be http or https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid registry URL %q: host is required", raw)
	}
	return nil
}

// CachePathForURL returns a URL-scoped cache file path beneath storeRoot so
// switching between the default catalogue and custom --registry URLs never
// collides or serves entries from the wrong catalogue.
func CachePathForURL(storeRoot, rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	name := hex.EncodeToString(sum[:8]) + ".json"
	return filepath.Join(storeRoot, "registry-cache", name)
}

// Registry fetches the current set of registry entries.
type Registry interface {
	// Fetch returns the current registry entries.
	Fetch(ctx context.Context) ([]Entry, error)
}

// HTTP fetches a skill catalogue over HTTP, caching it locally with ETag
// revalidation so a later call can skip unchanged bodies and fall back to the
// last-known-good set when offline.
type HTTP struct {
	// URL is where the registry file is fetched from. Empty means DefaultURL.
	URL string
	// CachePath is where the last successful fetch is written. Empty means no
	// caching: every call fetches, and a failed fetch has nothing to fall
	// back to.
	CachePath string
	// TTL is how long a cached fetch is trusted before a new one is
	// attempted. Zero means DefaultTTL.
	TTL time.Duration
	// Client makes the HTTP request. Nil means http.DefaultClient.
	Client *http.Client
	// Now reports the current time. Nil means time.Now; tests override it to
	// control TTL expiry without sleeping.
	Now func() time.Time
}

// cacheFile is what CachePath holds: the URL it belongs to, ETag for
// conditional requests, the entries from the last successful fetch, and when
// that fetch happened.
type cacheFile struct {
	URL       string    `json:"url,omitempty"`
	ETag      string    `json:"etag,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
	Entries   []Entry   `json:"entries"`
}

// Fetch returns the current registry entries: from cache when the cache is
// still within TTL, from the network (using If-None-Match when an ETag was
// cached) otherwise, and from a stale cache as a last resort when the network
// fails. It errors only when the network fails and there is no usable cache to
// fall back to.
func (h *HTTP) Fetch(ctx context.Context) ([]Entry, error) {
	if err := ValidateURL(h.url()); err != nil {
		return nil, err
	}

	cached, cacheErr := h.readCache()
	now := h.now()

	if cacheErr == nil && now.Sub(cached.FetchedAt) < h.ttl() {
		return cached.Entries, nil
	}

	var etag string
	if cacheErr == nil {
		etag = cached.ETag
	}

	entries, newETag, notModified, err := h.fetchRemote(ctx, etag)
	if err != nil {
		if cacheErr == nil {
			return cached.Entries, nil
		}
		return nil, fmt.Errorf("fetch registry from %s: %w", h.url(), err)
	}

	if notModified {
		if cacheErr != nil {
			return nil, fmt.Errorf("fetch registry from %s: received 304 Not Modified without a local cache", h.url())
		}
		cached.FetchedAt = now
		if newETag != "" {
			cached.ETag = newETag
		}
		if h.CachePath != "" {
			_ = h.writeCache(cached)
		}
		return cached.Entries, nil
	}

	// A cache write failure (read-only disk, full disk) doesn't invalidate a
	// successful fetch: the cache is an optimization for the next call, not
	// a requirement for this one, so it is silently best-effort here.
	if h.CachePath != "" {
		_ = h.writeCache(cacheFile{
			URL:       h.url(),
			ETag:      newETag,
			FetchedAt: now,
			Entries:   entries,
		})
	}
	return entries, nil
}

func (h *HTTP) url() string {
	if h.URL != "" {
		return h.URL
	}
	return DefaultURL
}

func (h *HTTP) ttl() time.Duration {
	if h.TTL != 0 {
		return h.TTL
	}
	return DefaultTTL
}

func (h *HTTP) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *HTTP) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return http.DefaultClient
}

func (h *HTTP) fetchRemote(ctx context.Context, ifNoneMatch string) (entries []Entry, etag string, notModified bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url(), nil)
	if err != nil {
		return nil, "", false, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}

	resp, err := h.client().Do(req)
	if err != nil {
		return nil, "", false, err
	}
	defer func() { _ = resp.Body.Close() }()

	etag = resp.Header.Get("ETag")
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("unexpected status %s", resp.Status)
	}

	blob, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("read response: %w", err)
	}
	if len(blob) > maxResponseBytes {
		return nil, "", false, fmt.Errorf("registry response exceeds maximum size (%d bytes)", maxResponseBytes)
	}

	entries, err = decodeEntries(blob)
	if err != nil {
		return nil, "", false, err
	}
	return entries, etag, false, nil
}

// decodeEntries accepts both the v1 envelope object ({"schema_version": 1,
// "skills": [...]}) and legacy bare JSON arrays ([...]) for backward
// compatibility with existing self-hosted static files.
func decodeEntries(blob []byte) ([]Entry, error) {
	trimmed := bytes.TrimSpace(blob)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("parse registry: empty response")
	}

	if trimmed[0] == '[' {
		var entries []Entry
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, fmt.Errorf("parse registry: %w", err)
		}
		return entries, nil
	}

	var env indexV1
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, fmt.Errorf("parse registry: %w", err)
	}
	switch {
	case env.SchemaVersion <= 0:
		return nil, fmt.Errorf("parse registry: missing or invalid schema_version %d", env.SchemaVersion)
	case env.SchemaVersion > SchemaVersion:
		return nil, fmt.Errorf("unsupported registry schema_version %d (this satchel supports up to v%d; upgrade satchel to read this catalogue)", env.SchemaVersion, SchemaVersion)
	}
	if env.Skills == nil {
		return nil, fmt.Errorf("parse registry: missing skills array")
	}
	return env.Skills, nil
}

// readCache errors whenever there is nothing usable to fall back to: no
// CachePath configured, no file yet written, a cache recorded for a different
// URL, or a file Fetch cannot parse.
func (h *HTTP) readCache() (cacheFile, error) {
	if h.CachePath == "" {
		return cacheFile{}, fmt.Errorf("no cache configured")
	}
	blob, err := os.ReadFile(h.CachePath)
	if err != nil {
		return cacheFile{}, err
	}
	var cf cacheFile
	if err := json.Unmarshal(blob, &cf); err != nil {
		return cacheFile{}, fmt.Errorf("parse cache %s: %w", h.CachePath, err)
	}
	if cf.URL != "" && cf.URL != h.url() {
		return cacheFile{}, fmt.Errorf("cache URL mismatch")
	}
	return cf, nil
}

func (h *HTTP) writeCache(cf cacheFile) error {
	blob, err := json.Marshal(cf)
	if err != nil {
		return fmt.Errorf("encode cache: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(h.CachePath), 0o755); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}
	return os.WriteFile(h.CachePath, blob, 0o644)
}
