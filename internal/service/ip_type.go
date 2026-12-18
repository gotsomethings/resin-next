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
// The Anonymous-IP database is the primary “this is not residential” signal:
// any anonymizer flag (hosting provider, VPN, public proxy, Tor exit) means
// hosting. Absence of a flag is NOT proof of residential — unflagged ranges
// include VPN operators (e.g. SoftEther/VPN Gate) and IDC ASNs that the open
// list misses — so the fallback is the ASN-org classifier, and an ASN that
// matches neither hosting, mobile nor a consumer ISP is reported as unknown
// instead of being guessed as residential. ok=false means no data source could
// classify the IP.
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

	asnKind := ""
	if s.ASN != nil {
		if info, ok := s.ASN.Lookup(ip); ok {
			asnKind = platform.ClassifyIPType(platform.ASNInfo{ASN: info.Number, Org: info.Org})
		}
	}
	switch asnKind {
	case platform.IPTypeHosting, platform.IPTypeMobile, platform.IPTypeResidential:
		return asnKind, true
	}
	// ip-api is a supplementary source. Only its hosting/mobile flags are used:
	// its proxy flag flags everyday residential ISPs (Korea Telecom, SoftBank,
	// LG POWERCOMM) because VPN Gate servers sit on them, so it must never be
	// read as hosting. The ASN-org classifier above already had its say, which
	// keeps an ip-api hosting=false-positive (e.g. SoftBank) from winning.
	if s.IPAPI != nil {
		if r, ok := s.IPAPI.Lookup(ip); ok {
			if r.Mobile {
				return platform.IPTypeMobile, true
			}
			if r.Hosting {
				return platform.IPTypeHosting, true
			}
		}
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
