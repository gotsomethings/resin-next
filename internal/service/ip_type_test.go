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
	// The database is loaded and does not flag this IP, and there is no ASN
	// data: it must be unknown rather than guessed as residential.
	if kind, ok := svc.resolveIPType(netip.MustParseAddr("8.8.8.8")); !ok || kind != platform.IPTypeUnknown {
		t.Fatalf("unflagged IP: got (%q, %v), want (%q, true)", kind, ok, platform.IPTypeUnknown)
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

// ip_type_filters is a base dimension: it must stay validatable and saveable
// while the advanced master switch is off.
func TestValidatePlatformConfig_IPTypeFiltersWhenAdvancedDisabled(t *testing.T) {
	cfg := &platformConfig{
		AdvancedEnabled:                  false,
		ReverseProxyEmptyAccountBehavior: string(platform.ReverseProxyEmptyAccountBehaviorRandom),
		ReverseProxyMissAction:           string(platform.ReverseProxyMissActionTreatAsEmpty),
	}
	cfg.Policy.IPTypeFilters = []string{"residential"}
	if svcErr := validatePlatformConfig(cfg, true); svcErr != nil {
		t.Fatalf("valid ip_type_filters with advanced off must pass: %+v", svcErr)
	}
	cfg.Policy.IPTypeFilters = []string{"bogus"}
	if svcErr := validatePlatformConfig(cfg, true); svcErr == nil {
		t.Fatal("invalid ip_type_filters must be rejected even with advanced off")
	}
}

type fakeASNReader struct {
	recs map[string]geoip.ASNInfo
}

func (f *fakeASNReader) LookupASN(ip netip.Addr) (geoip.ASNInfo, bool) {
	rec, ok := f.recs[ip.String()]
	return rec, ok
}

func (f *fakeASNReader) Close() error { return nil }

// Unflagged by the Anonymous-IP database is not proof of residential: the ASN
// classifier decides, and an ASN that matches neither hosting, mobile nor a
// consumer ISP is unknown (never guessed as residential).
func TestResolveIPType_UnflaggedUsesASN(t *testing.T) {
	anon := &fakeAnonReader{recs: map[string]geoip.AnonymousInfo{}}
	asn := &fakeASNReader{recs: map[string]geoip.ASNInfo{
		"10.0.0.1": {Number: 4766, Org: "Korea Telecom"},
		"10.0.0.2": {Number: 36599, Org: "SoftEther Telecommunication Research Institute, LLC"},
		"10.0.0.3": {Number: 64512, Org: "Some Local Network"},
	}}
	svc := &ControlPlaneService{
		Anonymous: geoip.NewAnonymousServiceWithReader(anon),
		ASN:       geoip.NewASNServiceWithReader(asn),
	}

	if kind, _ := svc.resolveIPType(netip.MustParseAddr("10.0.0.1")); kind != platform.IPTypeResidential {
		t.Fatalf("consumer ISP: got %q, want residential", kind)
	}
	if kind, _ := svc.resolveIPType(netip.MustParseAddr("10.0.0.2")); kind != platform.IPTypeHosting {
		t.Fatalf("VPN operator ASN: got %q, want hosting", kind)
	}
	if kind, _ := svc.resolveIPType(netip.MustParseAddr("10.0.0.3")); kind != platform.IPTypeUnknown {
		t.Fatalf("IDC ASN with unrecognised name: got %q, want unknown", kind)
	}
}

// ip-api is a supplementary hosting signal: it fills gaps the offline list
// misses, but a residential ASN classification must not be overridden by it.
func TestResolveIPType_IPAPISupplement(t *testing.T) {
	anon := &fakeAnonReader{recs: map[string]geoip.AnonymousInfo{}}
	asn := &fakeASNReader{recs: map[string]geoip.ASNInfo{
		"10.0.0.10": {Number: 64512, Org: "Some Local Network"},
		"10.0.0.11": {Number: 17676, Org: "SoftBank Corp."},
	}}
	ipapi := geoip.NewIPAPIServiceWithRecords(map[string]geoip.IPAPIRecord{
		"10.0.0.10": {Query: "10.0.0.10", Hosting: true},
		"10.0.0.11": {Query: "10.0.0.11", Hosting: true}, // ip-api false positive
	})
	svc := &ControlPlaneService{
		Anonymous: geoip.NewAnonymousServiceWithReader(anon),
		ASN:       geoip.NewASNServiceWithReader(asn),
		IPAPI:     ipapi,
	}
	if kind, _ := svc.resolveIPType(netip.MustParseAddr("10.0.0.10")); kind != platform.IPTypeHosting {
		t.Fatalf("ip-api hosting must fill the gap: got %q", kind)
	}
	if kind, _ := svc.resolveIPType(netip.MustParseAddr("10.0.0.11")); kind != platform.IPTypeResidential {
		t.Fatalf("residential ASN must not be overridden by ip-api hosting: got %q", kind)
	}
}
