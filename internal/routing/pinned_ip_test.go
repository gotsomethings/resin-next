package routing_test

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/Resinat/Resin/internal/model"
	"github.com/Resinat/Resin/internal/routing"
)

// Pinning an account to an egress IP makes every request for that account land
// on a node with that IP, and the sticky lease keeps it there.
func TestPinnedIPAccount_RoutesToPinnedIPNode(t *testing.T) {
	pool, subMgr := setupPool(t)
	pinned := makeRoutableNode(t, pool, subMgr, `{"pin":"1"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)
	_ = makeRoutableNode(t, pool, subMgr, `{"pin":"2"}`, "5.6.7.8", "cloudflare.com", 10*time.Millisecond)

	router := makeRouter(pool, nil)
	const account = "ip-1.2.3.4"

	for i := 0; i < 20; i++ {
		res, err := router.RouteRequest(platName, account, "example.com")
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if res.EgressIP != netip.MustParseAddr("1.2.3.4") || res.NodeHash != pinned {
			t.Fatalf("iteration %d: routed to %s (%s), want pinned %s", i, res.EgressIP, res.NodeHash.Hex(), pinned.Hex())
		}
	}

	lease := router.ReadLease(model.LeaseKey{PlatformID: platID, Account: account})
	if lease == nil {
		t.Fatal("pinned account must have a sticky lease")
	}
	if lease.EgressIP != "1.2.3.4" || lease.NodeHash != pinned.Hex() {
		t.Fatalf("lease = %+v, want ip 1.2.3.4 on %s", lease, pinned.Hex())
	}
	// TTL follows StickyTTLNs (1h in setupPool).
	ttl := time.Duration(lease.ExpiryNs - lease.CreatedAtNs)
	if ttl < 55*time.Minute || ttl > 65*time.Minute {
		t.Fatalf("lease TTL = %s, want ~1h", ttl)
	}
}

// A pinned IP that no node in the pool has is an explicit error, never a
// silent fallback to a random node.
func TestPinnedIPAccount_UnknownIPFails(t *testing.T) {
	pool, subMgr := setupPool(t)
	_ = makeRoutableNode(t, pool, subMgr, `{"pin":"1"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)

	router := makeRouter(pool, nil)
	_, err := router.RouteRequest(platName, "ip-9.9.9.9", "example.com")
	if !errors.Is(err, routing.ErrPinnedIPUnavailable) {
		t.Fatalf("err = %v, want ErrPinnedIPUnavailable", err)
	}
}

// The IP exists in the pool but the node is not routable in the platform
// (blacklisted or cut by latency_top_n): still an explicit error.
func TestPinnedIPAccount_UnroutableNodeFails(t *testing.T) {
	t.Run("blacklisted", func(t *testing.T) {
		pool, subMgr := setupPool(t)
		pinned := makeRoutableNode(t, pool, subMgr, `{"pin":"blk1"}`, "1.2.3.4", "cloudflare.com", 10*time.Millisecond)
		_ = makeRoutableNode(t, pool, subMgr, `{"pin":"blk2"}`, "5.6.7.8", "cloudflare.com", 10*time.Millisecond)
		plat, ok := pool.GetPlatform(platID)
		if !ok {
			t.Fatal("platform missing")
		}
		plat.Verdict.Enabled = true
		plat.BlacklistLookup = func(ip netip.Addr) bool { return ip == netip.MustParseAddr("1.2.3.4") }
		pool.RebuildPlatform(plat)
		if plat.View().Contains(pinned) {
			t.Fatal("precondition: blacklisted node must not be routable")
		}

		router := makeRouter(pool, nil)
		_, err := router.RouteRequest(platName, "ip-1.2.3.4", "example.com")
		if !errors.Is(err, routing.ErrPinnedIPUnavailable) {
			t.Fatalf("err = %v, want ErrPinnedIPUnavailable", err)
		}
	})

	t.Run("cut-by-latency-top-n", func(t *testing.T) {
		pool, subMgr := setupPool(t)
		pinned := makeRoutableNode(t, pool, subMgr, `{"pin":"top1"}`, "1.2.3.4", "cloudflare.com", 200*time.Millisecond)
		_ = makeRoutableNode(t, pool, subMgr, `{"pin":"top2"}`, "5.6.7.8", "cloudflare.com", 10*time.Millisecond)
		plat, ok := pool.GetPlatform(platID)
		if !ok {
			t.Fatal("platform missing")
		}
		plat.Policy.LatencyTopN = 1
		pool.RebuildPlatform(plat)
		if plat.View().Contains(pinned) {
			t.Fatal("precondition: slower node must be cut by latency_top_n=1")
		}

		router := makeRouter(pool, nil)
		_, err := router.RouteRequest(platName, "ip-1.2.3.4", "example.com")
		if !errors.Is(err, routing.ErrPinnedIPUnavailable) {
			t.Fatalf("err = %v, want ErrPinnedIPUnavailable", err)
		}
	})
}

// Malformed pinned-IP accounts are rejected with ErrInvalidPinnedIP.
func TestPinnedIPAccount_MalformedAddressFails(t *testing.T) {
	pool, subMgr := setupPool(t)
	_ = makeRoutableNode(t, pool, subMgr, `{"pin":"1"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)

	router := makeRouter(pool, nil)
	for _, account := range []string{
		"ip-",
		"ip-not-an-ip",
		"ip-999.1.1.1",
		"ip-2001:db8::1",                     // IPv6 must use the colon-free ip6- form
		"ip6-",                               // missing digits
		"ip6-20010db8",                       // too short
		"ip6-zzzz0000zzzz0000zzzz0000zzzz00", // not hex
	} {
		_, err := router.RouteRequest(platName, account, "example.com")
		if !errors.Is(err, routing.ErrInvalidPinnedIP) {
			t.Fatalf("account %q: err = %v, want ErrInvalidPinnedIP", account, err)
		}
	}
}

// IPv6 uses ip6-<32 hex digits>: no colons, so Basic auth "user:pass" cannot
// split the account. The prefix is case-insensitive.
func TestPinnedIPAccount_IPv6HexEncoding(t *testing.T) {
	pool, subMgr := setupPool(t)
	h6 := makeRoutableNode(t, pool, subMgr, `{"pin":"v6"}`, "2001:db8::1", "cloudflare.com", 50*time.Millisecond)
	_ = makeRoutableNode(t, pool, subMgr, `{"pin":"v4"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)

	router := makeRouter(pool, nil)
	for _, account := range []string{
		"ip6-20010db8000000000000000000000001",
		"IP6-20010DB8000000000000000000000001",
	} {
		res, err := router.RouteRequest(platName, account, "example.com")
		if err != nil {
			t.Fatalf("account %q: %v", account, err)
		}
		if res.NodeHash != h6 || res.EgressIP != netip.MustParseAddr("2001:db8::1") {
			t.Fatalf("account %q routed to %s (%s), want 2001:db8::1", account, res.EgressIP, res.NodeHash.Hex())
		}
	}
}

// Ordinary accounts keep the old behaviour: random node, sticky afterwards.
func TestNonPinnedAccount_BehaviourUnchanged(t *testing.T) {
	pool, subMgr := setupPool(t)
	h1 := makeRoutableNode(t, pool, subMgr, `{"pin":"n1"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)
	h2 := makeRoutableNode(t, pool, subMgr, `{"pin":"n2"}`, "5.6.7.8", "cloudflare.com", 50*time.Millisecond)

	router := makeRouter(pool, nil)
	first, err := router.RouteRequest(platName, "acct-1", "example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	second, err := router.RouteRequest(platName, "acct-1", "example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if first.NodeHash != h1 && first.NodeHash != h2 {
		t.Fatalf("unexpected node %s", first.NodeHash.Hex())
	}
	if second.NodeHash != first.NodeHash {
		t.Fatalf("sticky account changed node from %s to %s", first.NodeHash.Hex(), second.NodeHash.Hex())
	}
}

// Failover (RebindLease) for a pinned account may switch to another node with
// the same IP, but never to a different IP.
func TestPinnedIPAccount_FailoverKeepsPinnedIP(t *testing.T) {
	pool, subMgr := setupPool(t)
	h1 := makeRoutableNode(t, pool, subMgr, `{"pin":"f1"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)
	h2 := makeRoutableNode(t, pool, subMgr, `{"pin":"f2"}`, "1.2.3.4", "cloudflare.com", 60*time.Millisecond)
	_ = makeRoutableNode(t, pool, subMgr, `{"pin":"f3"}`, "5.6.7.8", "cloudflare.com", 10*time.Millisecond)

	router := makeRouter(pool, nil)
	res, err := router.RouteRequest(platName, "ip-1.2.3.4", "example.com")
	if err != nil {
		t.Fatalf("RouteRequest: %v", err)
	}
	rebound, err := router.RebindLease(platName, "ip-1.2.3.4", "example.com", res.NodeHash)
	if err != nil {
		t.Fatalf("RebindLease: %v", err)
	}
	if rebound.EgressIP != netip.MustParseAddr("1.2.3.4") {
		t.Fatalf("failover changed pinned IP to %s", rebound.EgressIP)
	}
	if rebound.NodeHash != h1 && rebound.NodeHash != h2 {
		t.Fatalf("failover picked node %s, want one of the 1.2.3.4 nodes", rebound.NodeHash.Hex())
	}
	// With only one node left for the IP, failover must fail rather than move
	// to the 5.6.7.8 node.
	single := makeRoutableNode(t, pool, subMgr, `{"pin":"f4"}`, "9.9.9.9", "cloudflare.com", 50*time.Millisecond)
	if _, err := router.RebindLease(platName, "ip-9.9.9.9", "example.com", single); !errors.Is(err, routing.ErrPinnedIPUnavailable) {
		t.Fatalf("err = %v, want ErrPinnedIPUnavailable when no alternate node shares the pinned IP", err)
	}
}

// A pinned account whose stored lease points at a different IP is rebuilt on
// the pinned IP (never kept on the stale node).
func TestPinnedIPAccount_StaleLeaseToOtherIPIsRebuilt(t *testing.T) {
	pool, subMgr := setupPool(t)
	pinned := makeRoutableNode(t, pool, subMgr, `{"pin":"s1"}`, "1.2.3.4", "cloudflare.com", 50*time.Millisecond)
	other := makeRoutableNode(t, pool, subMgr, `{"pin":"s2"}`, "5.6.7.8", "cloudflare.com", 50*time.Millisecond)

	router := makeRouter(pool, nil)
	now := time.Now()
	if err := router.UpsertLease(model.Lease{
		PlatformID:     platID,
		Account:        "ip-1.2.3.4",
		NodeHash:       other.Hex(),
		EgressIP:       "5.6.7.8",
		CreatedAtNs:    now.UnixNano(),
		ExpiryNs:       now.Add(time.Hour).UnixNano(),
		LastAccessedNs: now.UnixNano(),
	}); err != nil {
		t.Fatalf("UpsertLease: %v", err)
	}

	res, err := router.RouteRequest(platName, "ip-1.2.3.4", "example.com")
	if err != nil {
		t.Fatalf("RouteRequest: %v", err)
	}
	if res.EgressIP != netip.MustParseAddr("1.2.3.4") || res.NodeHash != pinned {
		t.Fatalf("got %s (%s), want pinned 1.2.3.4 on %s", res.EgressIP, res.NodeHash.Hex(), pinned.Hex())
	}
	lease := router.ReadLease(model.LeaseKey{PlatformID: platID, Account: "ip-1.2.3.4"})
	if lease == nil || lease.EgressIP != "1.2.3.4" || lease.NodeHash != pinned.Hex() {
		t.Fatalf("lease = %+v, want rebuilt on pinned node", lease)
	}
}
