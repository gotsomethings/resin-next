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

// resolveIPType classifies an egress IP.
//
// Source order: open-anonymous-ip (offline mmdb) → ip-api (cached) → ASN-org
// keywords. Each step only answers when it has a positive signal; otherwise the
// next one is tried, and an IP that no source recognises stays unknown (never
// guessed as residential).
//
// - open-anonymous-ip: any anonymizer flag (hosting provider / VPN / public
//   proxy / Tor exit) means hosting; is_residential_proxy is a positive
//   residential signal.
// - ip-api: only its hosting / mobile flags are used. Its proxy flag flags
//   everyday residential ISPs serving VPN Gate (Korea Telecom, LG POWERCOMM,
//   SoftBank …) and is never read as hosting.
// - ASN-org keywords: last resort, and still the only source for mobile when
//   ip-api has no record for the IP.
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
			// A residential-proxy record is a positive residential signal: the
			// address sits on a residential ISP. It is still a proxy, but the
			// bucket is about the network the address belongs to.
			if info.IsResidentialProxy {
				return platform.IPTypeResidential, true
			}
		}
	}

	// ASN classification is needed both as the fallback and as the veto for the
	// ip-api proxy flag below.
	asnKind := ""
	if s.ASN != nil {
		if info, ok := s.ASN.Lookup(ip); ok {
			asnKind = platform.ClassifyIPType(platform.ASNInfo{ASN: info.Number, Org: info.Org})
		}
	}

	if s.IPAPI != nil {
		if r, ok := s.IPAPI.Lookup(ip); ok {
			if r.Mobile {
				return platform.IPTypeMobile, true
			}
			if r.Hosting {
				return platform.IPTypeHosting, true
			}
			// ip-api flags every VPN Gate exit as proxy=true, and those sit on
			// consumer lines (Korea Telecom, LG POWERCOMM, SoftBank, KDDI …).
			// Only trust the proxy flag when the ASN is not a consumer ISP —
			// the ASN keyword classifier has the final say for those.
			if r.Proxy && asnKind != platform.IPTypeResidential {
				return platform.IPTypeHosting, true
			}
		}
	}

	switch asnKind {
	case platform.IPTypeHosting, platform.IPTypeMobile, platform.IPTypeResidential:
		return asnKind, true
	}
	if anonLoaded {
		return platform.IPTypeUnknown, true
	}
	if asnKind != "" {
		return asnKind, true
	}
	return "", false
}

// ipTypeLookupFunc returns the IP-type resolver used by platform filters.
// nil means no classification source is available at all, so ip_type_filters
// stays inactive.
func (s *ControlPlaneService) ipTypeLookupFunc() platform.IPTypeLookupFunc {
	if s == nil || (s.Anonymous == nil && s.ASN == nil && s.IPAPI == nil) {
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
