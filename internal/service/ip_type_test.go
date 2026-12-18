package service

import (
	"net/netip"
	"testing"

	"github.com/Resinat/Resin/internal/geoip"
	"github.com/Resinat/Resin/internal/platform"
)

type fakeAnonReader struct {
	recs map[string]geoip.AnonymousInfo
}

func (f *fakeAnonReader) LookupAnonymous(ip netip.Addr) (geoip.AnonymousInfo, bool) {
	rec, ok := f.recs[ip.String()]
	return rec, ok
}

func (f *fakeAnonReader) Close() error { return nil }

func TestResolveIPType_AnonymousRecord(t *testing.T) {
	reader := &fakeAnonReader{recs: map[string]geoip.AnonymousInfo{
		"5.9.0.1": {IsHostingProvider: true},
		"2.2.2.2": {IsResidentialProxy: true},
	}}
	svc := &ControlPlaneService{Anonymous: geoip.NewAnonymousServiceWithReader(reader)}

	if kind, ok := svc.resolveIPType(netip.MustParseAddr("5.9.0.1")); !ok || kind != platform.IPTypeHosting {
		t.Fatalf("hosting IP: got (%q, %v), want (%q, true)", kind, ok, platform.IPTypeHosting)
	}
	// A residential-proxy record stays in the residential bucket.
	if kind, ok := svc.resolveIPType(netip.MustParseAddr("2.2.2.2")); !ok || kind != platform.IPTypeResidential {
		t.Fatalf("residential-proxy IP: got (%q, %v), want (%q, true)", kind, ok, platform.IPTypeResidential)
	}
	// The database is loaded and does not flag this IP: it is residential.
	if kind, ok := svc.resolveIPType(netip.MustParseAddr("8.8.8.8")); !ok || kind != platform.IPTypeResidential {
		t.Fatalf("unflagged IP: got (%q, %v), want (%q, true)", kind, ok, platform.IPTypeResidential)
	}
}

func TestResolveIPType_NoSource(t *testing.T) {
	svc := &ControlPlaneService{}
	if _, ok := svc.resolveIPType(netip.MustParseAddr("8.8.8.8")); ok {
		t.Fatal("no data source must return ok=false")
	}
	if svc.ipTypeLookupFunc() != nil {
		t.Fatal("no data source must yield a nil lookup")
	}
}
