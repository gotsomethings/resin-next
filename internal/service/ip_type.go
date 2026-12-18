package service

import (
	"net/netip"

	"github.com/Resinat/Resin/internal/geoip"
	"github.com/Resinat/Resin/internal/platform"
)

// classifyAnonymous maps an Anonymous-IP record to the coarse ip_type bucket.
// Every anonymizer flag except residential proxy is treated as non-residential
// (hosting): VPN servers, public proxies, Tor exits and hosting-provider ranges
// are what "住宅 IP" filtering wants to exclude. A residential-proxy record is
// still on a residential ISP, so it stays in the residential bucket.
func classifyAnonymous(info geoip.AnonymousInfo) string {
	if info.IsHostingProvider || info.IsAnonymousVPN || info.IsPublicProxy ||
		info.IsTorExitNode || info.IsAnonymous {
		return platform.IPTypeHosting
	}
	return platform.IPTypeResidential
}

// resolveIPType classifies an egress IP. The Anonymous-IP database is the
// primary signal; ASN-org keywords still cover mobile (the anonymous DB has no
// mobile flag) and catch hosting providers the open list misses. When the
// Anonymous-IP database is loaded and does not flag an IP, the IP is reported
// as residential (not flagged as an anonymizer). ok=false means no data source
// could classify the IP.
func (s *ControlPlaneService) resolveIPType(ip netip.Addr) (string, bool) {
	if s == nil || !ip.IsValid() {
		return "", false
	}

	anonLoaded := false
	if s.Anonymous != nil {
		if loaded, _, _ := s.Anonymous.Status(); loaded {
			anonLoaded = true
		}
		if info, ok := s.Anonymous.Lookup(ip); ok {
			anonLoaded = true
			if classifyAnonymous(info) == platform.IPTypeHosting {
				return platform.IPTypeHosting, true
			}
		}
	}

	asnKind := ""
	if s.ASN != nil {
		if info, ok := s.ASN.Lookup(ip); ok {
			asnKind = platform.ClassifyIPType(platform.ASNInfo{ASN: info.Number, Org: info.Org})
		}
	}
	if asnKind == platform.IPTypeHosting || asnKind == platform.IPTypeMobile {
		return asnKind, true
	}
	if anonLoaded {
		return platform.IPTypeResidential, true
	}
	if asnKind != "" && asnKind != platform.IPTypeUnknown {
		return asnKind, true
	}
	return "", false
}

// ipTypeLookupFunc returns the IP-type resolver used by platform filters.
// nil means no classification source is available at all, so ip_type_filters
// stays inactive.
func (s *ControlPlaneService) ipTypeLookupFunc() platform.IPTypeLookupFunc {
	if s == nil || (s.Anonymous == nil && s.ASN == nil) {
		return nil
	}
	return func(ip netip.Addr) (string, bool) {
		return s.resolveIPType(ip)
	}
}

// IPTypeLookup exposes the IP-type resolver for callers outside this package
// (boot-time reattachment on platforms built from the database).
func (s *ControlPlaneService) IPTypeLookup() platform.IPTypeLookupFunc {
	return s.ipTypeLookupFunc()
}

// ASNLookup exposes the ASN resolver for the same boot-time reattachment.
func (s *ControlPlaneService) ASNLookup() platform.ASNLookupFunc {
	return s.asnLookupFunc()
}
