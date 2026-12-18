package service

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/Resinat/Resin/internal/model"
	"github.com/Resinat/Resin/internal/node"
	"github.com/Resinat/Resin/internal/state"
	"github.com/Resinat/Resin/internal/platform"
	"github.com/Resinat/Resin/internal/subscription"
	"github.com/Resinat/Resin/internal/testutil"
	"github.com/Resinat/Resin/internal/topology"
)

// A manual blacklist must take effect on the routable view immediately: the
// pool rebuilds the platform view right away instead of waiting for the next
// subscription refresh or probe verdict change.
func TestSetPlatformEgressBlacklist_RebuildsRoutableViewImmediately(t *testing.T) {
	dir := t.TempDir()
	engine, closer, err := state.PersistenceBootstrap(filepath.Join(dir, "state"), filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("PersistenceBootstrap: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	row := model.Platform{
		ID:                     platform.DefaultPlatformID,
		Name:                   platform.DefaultPlatformName,
		StickyTTLNs:            int64(2 * time.Hour),
		ReverseProxyMissAction: string(platform.ReverseProxyMissActionTreatAsEmpty),
		AllocationPolicy:       string(platform.AllocationPolicyBalanced),
		UpdatedAtNs:            time.Now().UnixNano(),
	}
	if err := engine.UpsertPlatform(row); err != nil {
		t.Fatalf("UpsertPlatform: %v", err)
	}

	subMgr := topology.NewSubscriptionManager()
	sub := subscription.NewSubscription("sub-1", "sub-1", "https://example.com/sub", true, false)
	subMgr.Register(sub)

	pool := topology.NewGlobalNodePool(topology.PoolConfig{
		SubLookup:              subMgr.Lookup,
		GeoLookup:              func(netip.Addr) string { return "us" },
		MaxLatencyTableEntries: 16,
		MaxConsecutiveFailures: func() int { return 3 },
		LatencyDecayWindow:     func() time.Duration { return 10 * time.Minute },
	})

	verdicts := NewVerdictStore(nil)
	plat := platform.NewConfiguredPlatform(
		platform.DefaultPlatformID,
		platform.DefaultPlatformName,
		node.TagFilter{},
		nil,
		int64(2*time.Hour),
		string(platform.ReverseProxyMissActionTreatAsEmpty),
		string(platform.ReverseProxyEmptyAccountBehaviorRandom),
		"",
		string(platform.AllocationPolicyBalanced),
		true,
	)
	plat.AdvancedEnabled = true
	plat.Probe.Enabled = false
	plat.Verdict.Enabled = true
	plat.BlacklistLookup = func(ip netip.Addr) bool {
		return verdicts.IsBlacklisted(plat.ID, ip)
	}
	pool.RegisterPlatform(plat)

	raw := []byte(`{"type":"ss","server":"9.9.9.1","port":443}`)
	h := node.HashFromRawOptions(raw)
	pool.AddNodeFromSub(h, raw, sub.ID)
	sub.ManagedNodes().StoreNode(h, subscription.ManagedNode{Tags: []string{"all"}})
	entry, ok := pool.GetEntry(h)
	if !ok {
		t.Fatal("entry missing")
	}
	ob := testutil.NewNoopOutbound()
	entry.Outbound.Store(&ob)
	entry.CircuitOpenSince.Store(0)
	entry.SetEgressIP(netip.MustParseAddr("1.2.3.4"))
	entry.LatencyTable.LoadEntry("example.com", node.DomainLatencyStats{Ewma: 100 * time.Millisecond, LastUpdated: time.Now()})
	pool.RebuildPlatform(plat)
	if got := plat.View().Size(); got != 1 {
		t.Fatalf("precondition: routable view size = %d, want 1", got)
	}

	cp := &ControlPlaneService{Engine: engine, Pool: pool, Verdicts: verdicts, SubMgr: subMgr}
	changed, err := cp.SetPlatformEgressBlacklist(plat.ID, "1.2.3.4", true)
	if err != nil || !changed {
		t.Fatalf("blacklist: changed=%v err=%v", changed, err)
	}
	if got := plat.View().Size(); got != 0 {
		t.Fatalf("blacklisted IP must leave the routable view immediately, got size %d", got)
	}

	changed, err = cp.SetPlatformEgressBlacklist(plat.ID, "1.2.3.4", false)
	if err != nil || !changed {
		t.Fatalf("unblacklist: changed=%v err=%v", changed, err)
	}
	if got := plat.View().Size(); got != 1 {
		t.Fatalf("released IP must return to the routable view immediately, got size %d", got)
	}
}
