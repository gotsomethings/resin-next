package geoip

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// IPAPIRecord is the subset of an ip-api.com batch response we keep. Only the
// hosting / mobile flags participate in classification; "proxy" is stored for
// reference but must NEVER be read as hosting (residential ISPs serving VPN
// gateways are flagged proxy=true by ip-api).
type IPAPIRecord struct {
	Query   string `json:"query"`
	Status  string `json:"status"`
	Country string `json:"country"`
	ISP     string `json:"isp"`
	Org     string `json:"org"`
	AS      string `json:"as"`
	ASName  string `json:"asname"`
	Proxy   bool   `json:"proxy"`
	Hosting bool   `json:"hosting"`
	Mobile  bool   `json:"mobile"`
}

type ipapiCacheEntry struct {
	IPAPIRecord
	CachedAt int64 `json:"cached_at"`
}

type ipapiCacheFile struct {
	Version int                        `json:"version"`
	Entries map[string]ipapiCacheEntry `json:"entries"`
}

// IPAPIBatchURL is the free-tier batch endpoint. Free tier is HTTP only.
const IPAPIBatchURL = "http://ip-api.com/batch?fields=status,message,query,country,isp,org,as,asname,proxy,hosting,mobile"

const (
	ipapiCacheVersion   = 1
	ipapiCacheTTL       = 7 * 24 * time.Hour
	ipapiBatchSize      = 100
	ipapiBatchInterval  = 2 * time.Second
	ipapiRequestTimeout = 15 * time.Second
)

// IPAPIFetcher performs one batch lookup. Swap in tests.
type IPAPIFetcher func(ctx context.Context, ips []string) ([]IPAPIRecord, error)

// IPAPIService keeps a cached ip-api lookup keyed by IP. The cache is persisted
// to a JSON file so a restart does not lose it; entries expire after 7 days.
type IPAPIService struct {
	mu     sync.RWMutex
	cache  map[string]ipapiCacheEntry
	path   string
	fetch  IPAPIFetcher
	client *http.Client
}

// NewIPAPIService creates a service that persists its cache at path.
func NewIPAPIService(path string) *IPAPIService {
	s := &IPAPIService{
		cache:  make(map[string]ipapiCacheEntry),
		path:   path,
		client: &http.Client{Timeout: ipapiRequestTimeout},
	}
	s.fetch = s.httpFetch
	return s
}

// NewIPAPIServiceWithRecords returns a service backed by pre-seeded records
// (tests and callers that already have a cache in memory).
func NewIPAPIServiceWithRecords(recs map[string]IPAPIRecord) *IPAPIService {
	s := NewIPAPIService("")
	now := time.Now().UnixNano()
	for ip, r := range recs {
		s.cache[ip] = ipapiCacheEntry{IPAPIRecord: r, CachedAt: now}
	}
	return s
}

// Load reads the persisted cache file. Missing file is not an error.
func (s *IPAPIService) Load() {
	if s == nil || s.path == "" {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var f ipapiCacheFile
	if err := json.Unmarshal(b, &f); err != nil || f.Version != ipapiCacheVersion {
		return
	}
	s.mu.Lock()
	for ip, e := range f.Entries {
		s.cache[ip] = e
	}
	s.mu.Unlock()
}

func (s *IPAPIService) save() {
	if s == nil || s.path == "" {
		return
	}
	s.mu.RLock()
	f := ipapiCacheFile{Version: ipapiCacheVersion, Entries: make(map[string]ipapiCacheEntry, len(s.cache))}
	for k, v := range s.cache {
		f.Entries[k] = v
	}
	s.mu.RUnlock()
	b, err := json.Marshal(&f)
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

// Lookup returns the cached record for ip. ok=false means "not cached".
func (s *IPAPIService) Lookup(ip netip.Addr) (IPAPIRecord, bool) {
	if s == nil || !ip.IsValid() {
		return IPAPIRecord{}, false
	}
	ip = ip.Unmap()
	s.mu.RLock()
	e, ok := s.cache[ip.String()]
	s.mu.RUnlock()
	if !ok {
		return IPAPIRecord{}, false
	}
	if time.Since(time.Unix(0, e.CachedAt)) > ipapiCacheTTL {
		return IPAPIRecord{}, false
	}
	return e.IPAPIRecord, true
}

// Count returns how many entries the cache holds.
func (s *IPAPIService) Count() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.cache)
}

// Missing returns the IPs that have no fresh cache entry.
func (s *IPAPIService) Missing(ips []netip.Addr) []string {
	out := make([]string, 0, len(ips))
	seen := make(map[string]struct{}, len(ips))
	now := time.Now().UnixNano()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, ip := range ips {
		if !ip.IsValid() {
			continue
		}
		ip = ip.Unmap()
		if !ip.Is4() { // free tier: IPv4 only
			continue
		}
		key := ip.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if e, ok := s.cache[key]; ok && now-e.CachedAt < int64(ipapiCacheTTL) {
			continue
		}
		out = append(out, key)
	}
	return out
}

// Refresh queries ip-api for every IP in ips that has no fresh cache entry,
// in batches of 100 with a 2s pause (free tier allows 45 requests/minute).
func (s *IPAPIService) Refresh(ctx context.Context, ips []netip.Addr) (int, error) {
	if s == nil {
		return 0, nil
	}
	pending := s.Missing(ips)
	if len(pending) == 0 {
		return 0, nil
	}
	updated := 0
	var firstErr error
	for start := 0; start < len(pending); start += ipapiBatchSize {
		if ctx.Err() != nil {
			break
		}
		end := start + ipapiBatchSize
		if end > len(pending) {
			end = len(pending)
		}
		recs, err := s.fetch(ctx, pending[start:end])
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			now := time.Now().UnixNano()
			s.mu.Lock()
			for _, r := range recs {
				if r.Status != "" && r.Status != "success" || r.Query == "" {
					continue
				}
				s.cache[r.Query] = ipapiCacheEntry{IPAPIRecord: r, CachedAt: now}
				updated++
			}
			s.mu.Unlock()
		}
		if end < len(pending) {
			select {
			case <-ctx.Done():
			case <-time.After(ipapiBatchInterval):
			}
		}
	}
	if updated > 0 {
		s.save()
	}
	return updated, firstErr
}

func (s *IPAPIService) httpFetch(ctx context.Context, ips []string) ([]IPAPIRecord, error) {
	body, err := json.Marshal(ips)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, IPAPIBatchURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "resin-next")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ipapi: status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var recs []IPAPIRecord
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// DefaultIPAPICachePath returns the cache file path inside cacheDir.
func DefaultIPAPICachePath(cacheDir string) string {
	return filepath.Join(cacheDir, "ip-api-cache.json")
}
