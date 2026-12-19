package service

import (
	"net/netip"
	"testing"
	"time"

	"github.com/Resinat/Resin/internal/node"
	"github.com/Resinat/Resin/internal/platform"
	"github.com/Resinat/Resin/internal/routing"
	"github.com/Resinat/Resin/internal/subscription"
	"github.com/Resinat/Resin/internal/testutil"
	"github.com/Resinat/Resin/internal/topology"
)

func newPinLeaseTestService() (*ControlPlaneService, *platform.Platform, *subscription.Subscription) {
	subMgr := topology.NewSubscriptionManager()
	pool := topology.NewGlobalNodePool(topology.PoolConfig{
		SubLookup:              subMgr.Lookup,
		GeoLookup:              func(netip.Addr) string { return "us" },
		MaxLatencyTableEntries: 16,
		MaxConsecutiveFailures: func() int { return 3 },
		LatencyDecayWindow:     func() time.Duration { return 10 * time.Minute },
	})
	plat := platform.NewPlatform("plat-1", "Default", nil, nil)
	plat.StickyTTLNs = int64(2 * time.Hour)
	pool.RegisterPlatform(plat)

	sub := subscription.NewSubscription("sub-1", "sub-1", "https://example.com/sub", true, false)
	subMgr.Register(sub)

	router := routing.NewRouter(routing.RouterConfig{
		Pool:        pool,
		Authorities: func() []string { return []string{"cloudflare.com"} },
		P2CWindow:   func() time.Duration { return 10 * time.Minute },
	})
	return &ControlPlaneService{Pool: pool, SubMgr: subMgr, Router: router}, plat, sub
}

func addPinNode(t *testing.T, cp *ControlPlaneService, sub *subscription.Subscription, raw []byte, egressIP string, routable bool) node.Hash {
	t.Helper()
	h := node.HashFromRawOptions(raw)
	cp.Pool.AddNodeFromSub(h, raw, sub.ID)
	sub.ManagedNodes().StoreNode(h, subscription.ManagedNode{Tags: []string{"tag"}})
	entry, ok := cp.Pool.GetEntry(h)
	if !ok {
		t.Fatalf("node %s missing", h.Hex())
	}
	ob := testutil.NewNoopOutbound()
	entry.Outbound.Store(&ob)
	if egressIP != "" {
		entry.SetEgressIP(netip.MustParseAddr(egressIP))
	}
	if routable {
		entry.LatencyTable.Update("example.com", 25*time.Millisecond, 10*time.Minute)
		cp.Pool.RecordResult(h, true)
	}
	cp.Pool.NotifyNodeDirty(h)
	return h
}

func TestPinLease_PinsToRoutableNode(t *testing.T) {
	cp, plat, sub := newPinLeaseTestService()
	h := addPinNode(t, cp, sub, []byte(`{"type":"ss","server":"9.9.9.1","port":443}`), "1.2.3.4", true)
	cp.Pool.RebuildPlatform(plat)
	if !plat.View().Contains(h) {
		t.Fatal("precondition: node must be routable")
	}

	lease, err := cp.PinLease(plat.ID, "acct-1", h.Hex())
	if err != nil {
		t.Fatalf("PinLease: %v", err)
	}
	if lease.NodeHash != h.Hex() || lease.EgressIP != "1.2.3.4" {
		t.Fatalf("lease: %+v", lease)
	}
	exp, err := time.Parse(time.RFC3339Nano, lease.Expiry)
	if err != nil {
		t.Fatalf("parse expiry: %v", err)
	}
	if d := time.Until(exp); d < 90*time.Minute || d > 2*time.Hour+time.Minute {
		t.Fatalf("expiry should follow StickyTTL (~2h), got %s", d)
	}
	got, err := cp.GetLease(plat.ID, "acct-1")
	if err != nil || got.NodeHash != h.Hex() {
		t.Fatalf("GetLease: %+v err=%v", got, err)
	}
}

func TestPinLease_RejectsUnroutableAndUnknown(t *testing.T) {
	cp, plat, sub := newPinLeaseTestService()
	routable := addPinNode(t, cp, sub, []byte(`{"type":"ss","server":"9.9.9.2","port":443}`), "5.6.7.8", true)
	notRoutable := addPinNode(t, cp, sub, []byte(`{"type":"ss","server":"9.9.9.3","port":443}`), "5.6.7.9", false)
	noIP := addPinNode(t, cp, sub, []byte(`{"type":"ss","server":"9.9.9.4","port":443}`), "", false)
	cp.Pool.RebuildPlatform(plat)

	// The routable node still works as the control case.
	if _, err := cp.PinLease(plat.ID, "acct-ok", routable.Hex()); err != nil {
		t.Fatalf("control PinLease: %v", err)
	}
	if _, err := cp.PinLease(plat.ID, "acct-2", notRoutable.Hex()); err == nil {
		t.Fatal("node outside the routable view must be rejected (release the blacklist first)")
	}
	if _, err := cp.PinLease(plat.ID, "acct-3", noIP.Hex()); err == nil {
		t.Fatal("node without an egress IP must be rejected")
	}
	if _, err := cp.PinLease(plat.ID, "acct-4", "00112233445566778899aabbccddeeff"); err == nil {
		t.Fatal("unknown node must be rejected")
	}
	if _, err := cp.PinLease(plat.ID, "acct-5", "not-hex"); err == nil {
		t.Fatal("malformed node hash must be rejected")
	}
}
