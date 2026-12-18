package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Resinat/Resin/internal/api"
	"github.com/Resinat/Resin/internal/buildinfo"
	"github.com/Resinat/Resin/internal/config"
	"github.com/Resinat/Resin/internal/geoip"
	"github.com/Resinat/Resin/internal/metrics"
	"github.com/Resinat/Resin/internal/netutil"
	"github.com/Resinat/Resin/internal/node"
	"github.com/Resinat/Resin/internal/platform"
	"github.com/Resinat/Resin/internal/probe"
	"github.com/Resinat/Resin/internal/proxy"
	"github.com/Resinat/Resin/internal/requestlog"
	"github.com/Resinat/Resin/internal/routing"
	"github.com/Resinat/Resin/internal/service"
	"github.com/Resinat/Resin/internal/state"
	"github.com/joho/godotenv"
)

type resinApp struct {
	envCfg          *config.EnvConfig
	runtimeCfg      *atomic.Pointer[config.RuntimeConfig]
	accountMatcher  *proxy.AccountMatcherRuntime
	geoSvc          *geoip.Service
	asnSvc          *geoip.ASNService
	anonSvc         *geoip.AnonymousService
	ipapiSvc        *geoip.IPAPIService
	topoRuntime     *topologyRuntime
	flushWorker     *state.CacheFlushWorker
	metricsDB       *metrics.MetricsRepo
	metricsManager  *metrics.Manager
	requestlogRepo  *requestlog.Repo
	requestlogSvc   *requestlog.Service
	endpointManager *endpointRuntimeManager
	transportPool   *proxy.OutboundTransportPool
	platformProbe   *probe.PlatformProbe
	verdicts        *service.VerdictStore
	governor        *probe.Governor
	ipapiStopCh     chan struct{}
}

func run() error {
	if err := loadDotenvFile(".env"); err != nil {
		return err
	}

	envCfg, err := config.LoadEnvConfig()
	if err != nil {
		return err
	}

	engine, dbCloser, err := state.PersistenceBootstrap(envCfg.StateDir, envCfg.CacheDir)
	if err != nil {
		return fmt.Errorf("persistence bootstrap: %w", err)
	}
	log.Println("Persistence bootstrap complete")

	app, err := newResinApp(envCfg, engine)
	if err != nil {
		_ = dbCloser.Close()
		return err
	}

	serverErrCh := app.startServers()
	runtimeErr := waitForShutdown(serverErrCh)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app.shutdown(ctx)

	if err := dbCloser.Close(); err != nil {
		log.Printf("Persistence close error: %v", err)
	}
	if runtimeErr != nil {
		return fmt.Errorf("runtime server error: %w", runtimeErr)
	}
	return nil
}

func loadDotenvFile(path string) error {
	if err := godotenv.Load(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("load %s: %w", path, err)
	}
	return nil
}

func newResinApp(envCfg *config.EnvConfig, engine *state.StateEngine) (*resinApp, error) {
	app := &resinApp{
		envCfg:     envCfg,
		runtimeCfg: &atomic.Pointer[config.RuntimeConfig]{},
	}
	app.runtimeCfg.Store(loadRuntimeConfig(engine))
	if err := ensureDefaultAccountHeaderRule(engine); err != nil {
		return nil, err
	}
	app.accountMatcher = buildAccountMatcher(engine)

	retryDL, err := app.initTopologyRuntime(engine)
	if err != nil {
		return nil, err
	}
	app.wireRetryDownloader(retryDL)

	if err := app.bootstrapFromPersistence(engine); err != nil {
		return nil, err
	}
	if err := app.initObservability(); err != nil {
		return nil, err
	}
	if err := app.buildNetworkServers(engine); err != nil {
		return nil, err
	}

	app.startBackgroundServices()
	return app, nil
}

func (a *resinApp) initTopologyRuntime(engine *state.StateEngine) (*netutil.RetryDownloader, error) {
	// Phase 1: Create DirectDownloader and RetryDownloader shell.
	// NodePicker/ProxyFetch are nil initially; set after Pool + OutboundManager creation.
	direct := newDirectDownloader(a.envCfg)
	retryDL := &netutil.RetryDownloader{Direct: direct}

	// Phase 2: Construct GeoIP service (start after retry downloader wiring).
	a.geoSvc = newGeoIPService(a.envCfg.CacheDir, a.envCfg.GeoIPUpdateSchedule, retryDL)
	// The ASN database ships in the same release as country.mmdb; the GeoIP
	// service owns its download, verification, staleness check and hot reload.
	a.asnSvc = geoip.NewASNService(filepath.Join(a.envCfg.CacheDir, geoip.DefaultASNFilename))
	a.geoSvc.AttachASN(a.asnSvc)

	// The Anonymous-IP database (open-anonymous-ip, MaxMind-compatible) is the
	// primary source for ip_type classification. It comes from its own release;
	// the GeoIP service owns download, SHA256 verification, staleness and reload.
	a.anonSvc = geoip.NewAnonymousService(filepath.Join(a.envCfg.CacheDir, geoip.DefaultAnonymousFilename))
	a.geoSvc.AttachAnonymous(a.anonSvc)

	// ip-api is a supplementary ip_type source (hosting / mobile flags only; its
	// proxy flag is unusable). The cache is a local JSON file refreshed in the
	// background; classification never makes a network call.
	a.ipapiSvc = geoip.NewIPAPIService(geoip.DefaultIPAPICachePath(a.envCfg.CacheDir))
	a.ipapiSvc.Load()

	// Phase 3: Topology (pool, probe, scheduler).
	topoRuntime, err := newTopologyRuntime(
		engine,
		a.envCfg,
		a.runtimeCfg,
		a.geoSvc,
		retryDL,
		a.onProbeConnectionLifecycle,
		func(hash node.Hash) {
			if a.transportPool != nil {
				a.transportPool.Evict(hash)
			}
		},
	)
	if err != nil {
		return nil, fmt.Errorf("topology runtime: %w", err)
	}
	a.topoRuntime = topoRuntime

	// Phase 4: OutboundManager and Router (now that pool exists).
	log.Println("OutboundManager initialized with lifecycle callbacks")
	a.topoRuntime.router = routing.NewRouter(routing.RouterConfig{
		Pool: a.topoRuntime.pool,
		Authorities: func() []string {
			return runtimeConfigSnapshot(a.runtimeCfg).LatencyAuthorities
		},
		P2CWindow: func() time.Duration {
			return time.Duration(runtimeConfigSnapshot(a.runtimeCfg).P2CLatencyWindow)
		},
		NodeTagResolver: a.topoRuntime.pool.ResolveNodeDisplayTag,
		// Lease events are emitted synchronously on routing paths.
		// Keep this callback lightweight and non-blocking.
		OnLeaseEvent: func(e routing.LeaseEvent) {
			switch e.Type {
			case routing.LeaseCreate, routing.LeaseTouch, routing.LeaseReplace:
				engine.MarkLease(e.PlatformID, e.Account)
			case routing.LeaseRemove, routing.LeaseExpire:
				engine.MarkLeaseDelete(e.PlatformID, e.Account)
			}
			a.onLeaseEventForMetrics(e)
		},
	})
	a.topoRuntime.leaseCleaner = routing.NewLeaseCleaner(a.topoRuntime.router)
	log.Println("Router and LeaseCleaner initialized")
	return retryDL, nil
}

func (a *resinApp) onProbeConnectionLifecycle(op netutil.ConnLifecycleOp) {
	if a == nil || a.metricsManager == nil {
		return
	}
	switch op {
	case netutil.ConnLifecycleOpen:
		a.metricsManager.OnConnectionLifecycle(proxy.ConnectionOutbound, proxy.ConnectionOpen)
	case netutil.ConnLifecycleClose:
		a.metricsManager.OnConnectionLifecycle(proxy.ConnectionOutbound, proxy.ConnectionClose)
	}
}

func (a *resinApp) onLeaseEventForMetrics(e routing.LeaseEvent) {
	if a == nil || a.metricsManager == nil {
		return
	}

	op := metrics.LeaseOpTouch
	switch e.Type {
	case routing.LeaseCreate:
		op = metrics.LeaseOpCreate
	case routing.LeaseReplace:
		op = metrics.LeaseOpReplace
	case routing.LeaseRemove:
		op = metrics.LeaseOpRemove
	case routing.LeaseExpire:
		op = metrics.LeaseOpExpire
	}

	lifetimeNs := int64(0)
	if e.CreatedAtNs > 0 && op.HasLifetimeSample() {
		lifetimeNs = time.Now().UnixNano() - e.CreatedAtNs
	}

	a.metricsManager.OnLeaseEvent(metrics.LeaseMetricEvent{
		PlatformID: e.PlatformID,
		Op:         op,
		LifetimeNs: lifetimeNs,
	})
}

func (a *resinApp) wireRetryDownloader(retryDL *netutil.RetryDownloader) {
	// Phase 5: Complete RetryDownloader wiring (now that Pool + OutboundManager exist).
	retryDL.NodePicker = func(target string) (node.Hash, error) {
		res, err := a.topoRuntime.router.RouteRequest("", "", target)
		if err != nil {
			return node.Zero, err
		}
		return res.NodeHash, nil
	}
	retryDL.ProxyFetch = func(ctx context.Context, hash node.Hash, url string) ([]byte, error) {
		body, _, err := a.topoRuntime.outboundMgr.FetchWithUserAgent(ctx, hash, url, currentDownloadUserAgent())
		return body, err
	}
	log.Println("RetryDownloader wiring complete")
}

func (a *resinApp) bootstrapFromPersistence(engine *state.StateEngine) error {
	// Phase 6: Bootstrap topology data from persistence.
	if err := bootstrapTopology(engine, a.topoRuntime.subManager, a.topoRuntime.pool, a.envCfg); err != nil {
		return err
	}

	// Phase 6.1: Bootstrap nodes (steps 3-6: static, subscription_nodes, dynamic, latency).
	if err := bootstrapNodes(
		engine,
		a.topoRuntime.pool,
		a.topoRuntime.subManager,
		a.topoRuntime.outboundMgr,
		a.envCfg,
		runtimeConfigSnapshot(a.runtimeCfg).LatencyAuthorities,
	); err != nil {
		return err
	}

	// GeoIP moved to step 8 batch 1 (after lease restore, per DESIGN.md).

	// Phase 8.1: Rebuild platform views BEFORE lease restore.
	// DESIGN.md requires step 6 (rebuild) before step 7 (leases).
	a.topoRuntime.pool.RebuildAllPlatforms()
	log.Println("Platform rebuild complete")

	// Phase 9: Restore leases (AFTER rebuild so platform views are populated).
	leases, err := engine.LoadAllLeases()
	if err != nil {
		log.Printf("Warning: load leases: %v", err)
	} else if len(leases) > 0 {
		a.topoRuntime.router.RestoreLeases(leases)
		log.Printf("Restored %d leases from cache.db", len(leases))
	}

	flushReaders := newFlushReaders(a.topoRuntime.pool, a.topoRuntime.subManager, a.topoRuntime.router)
	a.flushWorker = state.NewCacheFlushWorker(
		engine,
		flushReaders,
		func() int { return runtimeConfigSnapshot(a.runtimeCfg).CacheFlushDirtyThreshold },
		func() time.Duration { return time.Duration(runtimeConfigSnapshot(a.runtimeCfg).CacheFlushInterval) },
		5*time.Second, // check tick
	)
	return nil
}

func (a *resinApp) initObservability() error {
	// Phase 10: Initialize observability services.
	requestLogCfg := deriveRequestLogRuntimeSettings(a.envCfg)
	metricsCfg := deriveMetricsManagerSettings(a.envCfg)

	metricsDB, err := metrics.NewMetricsRepo(filepath.Join(a.envCfg.LogDir, "metrics.db"))
	if err != nil {
		return fmt.Errorf("metrics DB: %w", err)
	}
	a.metricsDB = metricsDB

	a.metricsManager = metrics.NewManager(metrics.ManagerConfig{
		Repo:                        a.metricsDB,
		LatencyBinMs:                metricsCfg.LatencyBinMs,
		LatencyOverflowMs:           metricsCfg.LatencyOverflowMs,
		BucketSeconds:               metricsCfg.BucketSeconds,
		ThroughputRealtimeCapacity:  metricsCfg.ThroughputRealtimeCapacity,
		ThroughputIntervalSec:       metricsCfg.ThroughputIntervalSec,
		ConnectionsRealtimeCapacity: metricsCfg.ConnectionsRealtimeCapacity,
		ConnectionsIntervalSec:      metricsCfg.ConnectionsIntervalSec,
		LeasesRealtimeCapacity:      metricsCfg.LeasesRealtimeCapacity,
		LeasesIntervalSec:           metricsCfg.LeasesIntervalSec,
		RuntimeStats: &runtimeStatsAdapter{
			pool:   a.topoRuntime.pool,
			router: a.topoRuntime.router,
			authorities: func() []string {
				return runtimeConfigSnapshot(a.runtimeCfg).LatencyAuthorities
			},
		},
	})

	a.requestlogRepo = requestlog.NewRepo(
		a.envCfg.LogDir,
		requestLogCfg.DBMaxBytes,
		requestLogCfg.DBRetainCount,
	)
	if err := a.requestlogRepo.Open(); err != nil {
		return fmt.Errorf("requestlog repo open: %w", err)
	}
	a.requestlogSvc = requestlog.NewService(requestlog.ServiceConfig{
		Repo:          a.requestlogRepo,
		QueueSize:     requestLogCfg.QueueSize,
		FlushBatch:    requestLogCfg.FlushBatch,
		FlushInterval: requestLogCfg.FlushInterval,
	})
	return nil
}

// startIPAPIRefresher periodically pulls ip-api records for egress IPs that
// have no fresh cache entry. Classification itself never hits the network: it
// only reads the local cache, so an unavailable ip-api degrades gracefully.
func (a *resinApp) startIPAPIRefresher() {
	if a.ipapiSvc == nil {
		return
	}
	a.ipapiStopCh = make(chan struct{})
	go func() {
		const tick = 5 * time.Minute
		collect := func() []netip.Addr {
			seen := make(map[netip.Addr]struct{})
			var ips []netip.Addr
			a.topoRuntime.pool.Range(func(_ node.Hash, entry *node.NodeEntry) bool {
				if ip := entry.GetEgressIP(); ip.IsValid() {
					ip = ip.Unmap()
					if _, dup := seen[ip]; !dup {
						seen[ip] = struct{}{}
						ips = append(ips, ip)
					}
				}
				return true
			})
			return ips
		}

		run := func() {
			ips := collect()
			if len(ips) == 0 {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			updated, err := a.ipapiSvc.Refresh(ctx, ips)
			if err != nil {
				log.Printf("ip-api refresh: %v (updated=%d)", err, updated)
			} else if updated > 0 {
				log.Printf("ip-api refresh: cached %d new IP(s)", updated)
			}
		}

		run()
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		for {
			select {
			case <-a.ipapiStopCh:
				return
			case <-ticker.C:
				run()
			}
		}
	}()
	log.Println("ip-api refresher started (tick=5m)")
}

func (a *resinApp) startBackgroundServices() {
	// --- Step 8 Batch 1: CacheFlushWorker + GeoIP + MetricsManager ---
	a.flushWorker.Start()
	log.Println("Cache flush worker started")

	startGeoIPService(a.geoSvc)
	log.Println("GeoIP service started (batch 1)")

	a.startIPAPIRefresher()

	a.metricsManager.Start()
	log.Println("Metrics manager started (batch 1)")

	// --- Step 8 Batch 2: ProbeManager, RequestLog, LeaseCleaner, EphemeralCleaner ---
	a.topoRuntime.probeMgr.SetOnProbeEvent(func(kind string) {
		a.metricsManager.OnProbeEvent(metrics.ProbeEvent{Kind: metrics.ProbeKind(kind)})
	})

	a.topoRuntime.probeMgr.Start()
	log.Println("Probe manager started (batch 2)")

	a.requestlogSvc.Start()
	log.Println("Request log service started (batch 2)")

	a.topoRuntime.leaseCleaner.Start()
	log.Println("Lease cleaner started (batch 2)")

	a.topoRuntime.ephemeralCleaner.Start()
	log.Println("Ephemeral cleaner started (batch 2)")

	// --- Step 8 Batch 3: Subscription scheduler (force full refresh on start) ---
	a.topoRuntime.scheduler.Start()
	a.topoRuntime.scheduler.ForceRefreshAllAsync()
	log.Println("Subscription scheduler started; forced full refresh running in background (batch 3)")
}

func (a *resinApp) buildNetworkServers(engine *state.StateEngine) error {
	startedAt := time.Now().UTC()
	systemInfo := service.SystemInfo{
		Version:   buildinfo.Version,
		GitCommit: buildinfo.GitCommit,
		BuildTime: buildinfo.BuildTime,
		StartedAt: startedAt,
	}

	verdictStore := service.NewVerdictStore(engine.StateRepo)
	if persisted, err := engine.ListPlatforms(); err == nil {
		ids := make([]string, 0, len(persisted))
		for _, pl := range persisted {
			ids = append(ids, pl.ID)
		}
		if err := verdictStore.Load(ids); err != nil {
			log.Printf("verdict store load: %v", err)
		}
		// A platform that filters on probe statistics but never probes will never
		// collect samples, so those dimensions silently do nothing. Say so loudly;
		// we deliberately do NOT flip probe_enabled on the operator's behalf.
		for _, pl := range persisted {
			if pl.ProbeEnabled && (pl.ProbeURL != "" || !pl.AdvancedEnabled) {
				continue
			}
			var dims []string
			if pl.MinProbeSuccessRate > 0 {
				dims = append(dims, "min_probe_success_rate")
			}
			if pl.MinAliveStreak > 0 {
				dims = append(dims, "min_alive_streak")
			}
			if pl.MaxLastProbeAgeNs > 0 {
				dims = append(dims, "max_last_probe_age")
			}
			if pl.LatencyP95MaxMs > 0 {
				dims = append(dims, "latency_p95_max_ms")
			}
			if len(dims) > 0 {
				log.Printf("WARN platform %q (%s): probing is off (probe_enabled or probe_url), so %v will never take effect (no probe samples)",
					pl.Name, pl.ID, dims)
			}
		}
	}
	a.verdicts = verdictStore

	cpService := &service.ControlPlaneService{
		Verdicts:       verdictStore,
		RuntimeCfg:     a.runtimeCfg,
		EnvCfg:         a.envCfg,
		Engine:         engine,
		Pool:           a.topoRuntime.pool,
		SubMgr:         a.topoRuntime.subManager,
		Scheduler:      a.topoRuntime.scheduler,
		Router:         a.topoRuntime.router,
		ProbeMgr:       a.topoRuntime.probeMgr,
		GeoIP:          a.geoSvc,
		ASN:            a.asnSvc,
		Anonymous:      a.anonSvc,
		IPAPI:          a.ipapiSvc,
		MatcherRuntime: a.accountMatcher,
	}

	// ASN-based dimensions (asn_filters / ip_type_filters) need the ASN database.
	// evaluateNode deliberately treats them as inactive when no lookup is wired,
	// so a platform configured with them silently filters on nothing. Say which.
	asnReady := false
	if cpService.ASN != nil {
		if loaded, _, _ := cpService.ASN.Status(); loaded {
			asnReady = true
		}
	}
	if !asnReady {
		if platforms, err := engine.ListPlatforms(); err == nil {
			for _, pl := range platforms {
				var dims []string
				if len(pl.ASNFilters) > 0 {
					dims = append(dims, "asn_filters")
				}
				if len(pl.IPTypeFilters) > 0 {
					dims = append(dims, "ip_type_filters")
				}
				if len(dims) > 0 {
					log.Printf("WARN platform %q (%s): ASN database unavailable, so %v has no effect (dimensions skipped)",
						pl.Name, pl.ID, dims)
				}
			}
		}
	}

	verdictStore.SetCallbacks(
		func(platformID, ip string) {
			if n := cpService.EvictLeasesForIP(platformID, ip); n > 0 {
				log.Printf("verdict: %s blacklisted %s, evicted %d lease(s)", platformID, ip, n)
			}
		},
		func(platformID, ip string) {
			log.Printf("verdict: %s rehabilitated %s", platformID, ip)
		},
	)

	// The blacklist, ASN and IP-type lookups also have to be reattached on boot:
	// platforms built from the database carry no closures, so without this a
	// restart silently disables blacklist / ASN / IP-type filtering until the
	// platform is saved again.
	a.topoRuntime.pool.RangePlatforms(func(pl *platform.Platform) bool {
		pid := pl.ID
		pl.BlacklistLookup = func(ip netip.Addr) bool { return verdictStore.IsBlacklisted(pid, ip) }
		pl.ASNLookup = cpService.ASNLookup()
		pl.IPTypeLookup = cpService.IPTypeLookup()
		return true
	})
	// Views were built before the lookups existed; rebuild so filters apply.
	a.topoRuntime.pool.RebuildAllPlatforms()

	platformProbe := probe.NewPlatformProbe(probe.PlatformProbeConfig{
		Pool:   a.topoRuntime.pool,
		Verdict: verdictStore,
		Timeout: func() time.Duration { return a.envCfg.ProbeTimeout },
		OnVerdictChange: func(platformID string) {
			if plat, ok := a.topoRuntime.pool.GetPlatform(platformID); ok {
				a.topoRuntime.pool.RebuildPlatform(plat)
			}
		},
		Targets: func() []probe.PlatformTarget {
			var out []probe.PlatformTarget
			subLookup := a.topoRuntime.pool.MakeSubLookup()
			geo := a.geoSvc.Lookup
			a.topoRuntime.pool.RangePlatforms(func(pl *platform.Platform) bool {
				plat := pl
				out = append(out, probe.PlatformTarget{
					ID:              plat.ID,
					AdvancedEnabled: plat.AdvancedEnabled,
					Probe:           plat.Probe,
					Verdict:         plat.Verdict,
					Matches: func(entry *node.NodeEntry) bool {
						if !plat.AdvancedEnabled {
							return plat.MatchesBaseConfig(entry, subLookup, geo)
						}
						return plat.MatchesConfigFilters(entry, subLookup, geo)
					},
				})
				return true
			})
			return out
		},
	})
	cpService.PlatformProbe = platformProbe
	platformProbe.Start()
	a.platformProbe = platformProbe
	log.Println("Platform probe started")

	// Prune ledger rows for IPs that left the pool: an IP absent for more than the
	// grace window is dropped so a re-added source does not inherit an old verdict.
	go func() {
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		log.Println("Verdict ledger pruner started (tick=2m, grace=5m)")
		for range ticker.C {
			present := make(map[string]struct{})
			a.topoRuntime.pool.Range(func(_ node.Hash, entry *node.NodeEntry) bool {
				if ip := entry.GetEgressIP(); ip.IsValid() {
					present[ip.Unmap().String()] = struct{}{}
				}
				return true
			})
			if n, err := verdictStore.GC(time.Now().Add(-5*time.Minute), func(_, ip string) bool {
				_, ok := present[ip]
				return ok
			}); err != nil {
				log.Printf("verdict prune: %v", err)
			} else if n > 0 {
				log.Printf("verdict prune: removed %d ledger row(s) for IPs absent > 5m", n)
			}
		}
	}()

	governor := probe.NewGovernor(probe.GovernorConfig{
		Manager: a.topoRuntime.probeMgr,
		OnAdjust: func(effective int, reason string, at time.Time) {
			if a.runtimeCfg == nil {
				return
			}
			if cur := a.runtimeCfg.Load(); cur != nil {
				next := *cur
				next.ProbeConcurrencyEffective = effective
				next.ProbeConcurrencyReason = reason
				next.ProbeConcurrencyAdjustedAt = at.UTC().Format(time.RFC3339Nano)
				a.runtimeCfg.Store(&next)
			}
		},
		GC: func() {
			if a.verdicts == nil {
				return
			}
			retention := 72 * time.Hour
			if a.runtimeCfg != nil {
				if cur := a.runtimeCfg.Load(); cur != nil && time.Duration(cur.VerdictGCRetention) > 0 {
					retention = time.Duration(cur.VerdictGCRetention)
				}
			}
			live := make(map[string]struct{})
			a.topoRuntime.pool.Range(func(_ node.Hash, e *node.NodeEntry) bool {
				if ip := e.GetEgressIP(); ip.IsValid() {
					live[ip.String()] = struct{}{}
				}
				return true
			})
			if n, err := a.verdicts.GC(time.Now().Add(-retention), func(_, ip string) bool {
				_, ok := live[ip]
				return ok
			}); err != nil {
				log.Printf("verdict GC: %v", err)
			} else if n > 0 {
				log.Printf("verdict GC: removed %d stale egress IP rows", n)
			}
		},
	})
	governor.Start()
	a.governor = governor
	log.Println("Probe concurrency governor started")

	apiSrv := api.NewServerWithAddress(
		a.envCfg.ListenAddress,
		a.envCfg.ResinPort,
		a.envCfg.AdminToken,
		systemInfo,
		a.runtimeCfg,
		a.envCfg,
		cpService,
		int64(a.envCfg.APIMaxBodyBytes),
		a.requestlogRepo,
		a.metricsManager,
	)
	tokenActionHandler := api.NewTokenActionHandler(
		a.envCfg.ProxyToken,
		cpService,
		int64(a.envCfg.APIMaxBodyBytes),
	)

	proxyEvents := a.buildProxyEvents()
	outboundTransportCfg := proxy.OutboundTransportConfig{
		MaxIdleConns:        a.envCfg.ProxyTransportMaxIdleConns,
		MaxIdleConnsPerHost: a.envCfg.ProxyTransportMaxIdleConnsPerHost,
		IdleConnTimeout:     a.envCfg.ProxyTransportIdleConnTimeout,
	}
	if a.transportPool == nil {
		a.transportPool = proxy.NewOutboundTransportPool(outboundTransportCfg)
	}

	forwardProxy := proxy.NewForwardProxy(proxy.ForwardProxyConfig{
		ProxyToken:        a.envCfg.ProxyToken,
		Router:            a.topoRuntime.router,
		Pool:              a.topoRuntime.pool,
		Health:            a.topoRuntime.pool,
		Events:            proxyEvents,
		MetricsSink:       a.metricsManager,
		OutboundTransport: outboundTransportCfg,
		TransportPool:     a.transportPool,
		ProxyBypassRules:  a.envCfg.ProxyBypassRules,
	})

	reverseProxy := proxy.NewReverseProxy(proxy.ReverseProxyConfig{
		ProxyToken:        a.envCfg.ProxyToken,
		Router:            a.topoRuntime.router,
		Pool:              a.topoRuntime.pool,
		PlatformLookup:    a.topoRuntime.pool,
		Health:            a.topoRuntime.pool,
		Matcher:           a.accountMatcher,
		Events:            proxyEvents,
		MetricsSink:       a.metricsManager,
		OutboundTransport: outboundTransportCfg,
		TransportPool:     a.transportPool,
		ProxyBypassRules:  a.envCfg.ProxyBypassRules,
	})
	socks5Inbound := proxy.NewSocks5Inbound(proxy.Socks5InboundConfig{
		ProxyToken:       a.envCfg.ProxyToken,
		Router:           a.topoRuntime.router,
		Pool:             a.topoRuntime.pool,
		Health:           a.topoRuntime.pool,
		Events:           proxyEvents,
		MetricsSink:      a.metricsManager,
		ProxyBypassRules: a.envCfg.ProxyBypassRules,
	})

	endpointManager := newEndpointRuntimeManager(
		a.envCfg.ListenAddress,
		a.envCfg.ProxyToken,
		forwardProxy,
		reverseProxy,
		apiSrv.Handler(),
		tokenActionHandler,
		socks5Inbound,
		a.metricsManager,
	)
	cpService.EndpointRuntime = endpointManager
	defaultEndpoint := service.NewDefaultEndpoint(a.envCfg.ResinPort)
	if err := endpointManager.ApplyEndpoint(defaultEndpoint); err != nil {
		return fmt.Errorf("default endpoint listen: %w", err)
	}
	if err := restorePersistedEndpoints(engine, endpointManager); err != nil {
		endpointManager.RemoveEndpoint(service.DefaultEndpointID)
		return fmt.Errorf("load endpoints: %w", err)
	}
	a.endpointManager = endpointManager

	return nil
}

func restorePersistedEndpoints(engine *state.StateEngine, endpointManager *endpointRuntimeManager) error {
	customEndpoints, err := engine.ListEndpoints()
	if err != nil {
		return err
	}
	for _, endpoint := range customEndpoints {
		if !endpoint.Enabled {
			continue
		}
		if err := endpointManager.ApplyEndpoint(endpoint); err != nil {
			endpointManager.RecordEndpointError(endpoint, err)
			log.Printf("Endpoint %s on port %d unavailable: %v", endpoint.ID, endpoint.Port, err)
		}
	}
	return nil
}

func (a *resinApp) buildProxyEvents() proxy.ConfigAwareEventEmitter {
	// Composite emitter: requestlog handles EmitRequestLog, metricsManager handles EmitRequestFinished.
	composite := compositeEmitter{logSvc: a.requestlogSvc, metricsMgr: a.metricsManager}
	return proxy.ConfigAwareEventEmitter{
		Base: composite,
		RequestLogEnabled: func() bool {
			return runtimeConfigSnapshot(a.runtimeCfg).RequestLogEnabled
		},
		ReverseProxyLogDetailEnabled: func() bool {
			return runtimeConfigSnapshot(a.runtimeCfg).ReverseProxyLogDetailEnabled
		},
		ReverseProxyLogReqHeadersMaxBytes: func() int {
			return runtimeConfigSnapshot(a.runtimeCfg).ReverseProxyLogReqHeadersMaxBytes
		},
		ReverseProxyLogReqBodyMaxBytes: func() int {
			return runtimeConfigSnapshot(a.runtimeCfg).ReverseProxyLogReqBodyMaxBytes
		},
		ReverseProxyLogRespHeadersMaxBytes: func() int {
			return runtimeConfigSnapshot(a.runtimeCfg).ReverseProxyLogRespHeadersMaxBytes
		},
		ReverseProxyLogRespBodyMaxBytes: func() int {
			return runtimeConfigSnapshot(a.runtimeCfg).ReverseProxyLogRespBodyMaxBytes
		},
	}
}

func (a *resinApp) startServers() <-chan error {
	log.Printf(
		"Resin default endpoint starting on %s (%s)",
		formatListenAddress(a.envCfg.ListenAddress, a.envCfg.ResinPort),
		"HTTP + SOCKS5",
	)
	return a.endpointManager.Start()
}

func waitForShutdown(serverErrCh <-chan error) error {
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	select {
	case sig := <-quit:
		log.Printf("Received signal %s, shutting down...", sig)
		return nil
	case err := <-serverErrCh:
		log.Printf("Received server runtime error (%v), shutting down...", err)
		return err
	}
}

func formatListenAddress(listenAddress string, port int) string {
	return net.JoinHostPort(listenAddress, strconv.Itoa(port))
}

func formatListenURL(listenAddress string, port int) string {
	return "http://" + formatListenAddress(listenAddress, port)
}

func (a *resinApp) shutdown(ctx context.Context) {
	if err := a.endpointManager.Shutdown(ctx); err != nil {
		log.Printf("Server shutdown error: %v", err)
	}
	log.Println("Resin server stopped")
	if a.transportPool != nil {
		a.transportPool.CloseAll()
		log.Println("Outbound transport pool closed")
	}

	// Stop in order: event sources first, then sinks, then persistence.
	// 1. Stop all event sources (no more events after this).
	a.topoRuntime.leaseCleaner.Stop()
	log.Println("Lease cleaner stopped")

	a.topoRuntime.ephemeralCleaner.Stop()
	log.Println("Ephemeral cleaner stopped")

	a.topoRuntime.scheduler.Stop()
	log.Println("Subscription scheduler stopped")

	if a.governor != nil {
		a.governor.Stop()
		log.Println("Probe concurrency governor stopped")
	}
	if a.platformProbe != nil {
		a.platformProbe.Stop()
		log.Println("Platform probe stopped")
	}

	a.topoRuntime.probeMgr.Stop()
	log.Println("Probe manager stopped")

	a.geoSvc.Stop()
	log.Println("GeoIP service stopped")
	if a.ipapiStopCh != nil {
		close(a.ipapiStopCh)
		log.Println("ip-api refresher stopped")
	}

	// 2. Stop observability sinks (flush remaining data).
	a.requestlogSvc.Stop()
	log.Println("Request log service stopped")
	if err := a.requestlogRepo.Close(); err != nil {
		log.Printf("Request log repo close error: %v", err)
	}
	log.Println("Request log repo closed")

	a.metricsManager.Stop()
	log.Println("Metrics manager stopped")
	if err := a.metricsDB.Close(); err != nil {
		log.Printf("Metrics DB close error: %v", err)
	}
	log.Println("Metrics DB closed")

	// 3. Stop infrastructure.
	if a.topoRuntime.singboxBuilder != nil {
		if err := a.topoRuntime.singboxBuilder.Close(); err != nil {
			log.Printf("SingboxBuilder close error: %v", err)
		}
		log.Println("SingboxBuilder stopped")
	}

	a.flushWorker.Stop() // final cache flush before DB close
	log.Println("Server stopped")
}
