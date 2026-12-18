package geoip

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

func TestIPAPIService_RefreshAndLookup(t *testing.T) {
	path := t.TempDir() + "/ip-api-cache.json"
	svc := NewIPAPIService(path)
	svc.fetch = func(_ context.Context, ips []string) ([]IPAPIRecord, error) {
		out := make([]IPAPIRecord, 0, len(ips))
		for _, ip := range ips {
			out = append(out, IPAPIRecord{Query: ip, Status: "success", Hosting: ip == "5.9.0.1"})
		}
		return out, nil
	}
	n, err := svc.Refresh(context.Background(), []netip.Addr{
		netip.MustParseAddr("5.9.0.1"),
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2001:4860:4860::8888"), // IPv6 skipped (free tier is IPv4)
	})
	if err != nil || n != 2 {
		t.Fatalf("Refresh: n=%d err=%v", n, err)
	}
	if r, ok := svc.Lookup(netip.MustParseAddr("5.9.0.1")); !ok || !r.Hosting {
		t.Fatalf("lookup 5.9.0.1: %+v ok=%v", r, ok)
	}
	if _, ok := svc.Lookup(netip.MustParseAddr("1.1.1.1")); ok {
		t.Fatal("uncached IP must miss")
	}
	// Second Refresh must not re-query fresh entries.
	n, _ = svc.Refresh(context.Background(), []netip.Addr{netip.MustParseAddr("5.9.0.1")})
	if n != 0 {
		t.Fatalf("fresh entry re-queried: %d", n)
	}
	// Persisted to disk and reloadable.
	svc2 := NewIPAPIService(path)
	svc2.Load()
	if r, ok := svc2.Lookup(netip.MustParseAddr("8.8.8.8")); !ok || r.Hosting {
		t.Fatalf("reloaded cache miss: %+v ok=%v", r, ok)
	}
	// Expired entries are treated as missing.
	svc.mu.Lock()
	e := svc.cache["5.9.0.1"]
	e.CachedAt = time.Now().Add(-8 * 24 * time.Hour).UnixNano()
	svc.cache["5.9.0.1"] = e
	svc.mu.Unlock()
	if _, ok := svc.Lookup(netip.MustParseAddr("5.9.0.1")); ok {
		t.Fatal("expired entry must miss")
	}
}
