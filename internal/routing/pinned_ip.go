package routing

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// A pinned-IP account pins the account's sticky lease to one egress IP straight
// from the proxy username: "Platform.ip-<IPv4>" (e.g. KR-OC.ip-116.38.204.174).
//
// IPv6 needs a colon-free encoding because the proxy username is split on ':'
// (Basic auth is "username:password"), so IPv6 uses "ip6-<32 hex digits>"
// (the full 128-bit address, no colons, case-insensitive).
//
// Pinned accounts never fall back to a random node: a malformed address or an
// IP with no routable node in the platform is an error.
const (
	pinnedIPv4Prefix = "ip-"
	pinnedIPv6Prefix = "ip6-"
)

var (
	// ErrInvalidPinnedIP marks a pinned-IP account whose address part is
	// malformed or uses an unsupported form.
	ErrInvalidPinnedIP = errors.New("invalid pinned ip account")
	// ErrPinnedIPUnavailable marks a pinned IP that has no routable node in the
	// platform right now (unknown IP, blacklisted, or cut by policy).
	ErrPinnedIPUnavailable = errors.New("pinned ip unavailable")
)

// ParsePinnedIPAccount inspects a sticky account name.
//
// isPinned is true for any account starting with "ip-" or "ip6-"
// (case-insensitive). When isPinned is true a valid address is always returned
// with a nil error, or an error wrapping ErrInvalidPinnedIP — callers must not
// continue with normal random routing in that case.
func ParsePinnedIPAccount(account string) (addr netip.Addr, isPinned bool, err error) {
	lower := strings.ToLower(account)
	switch {
	case strings.HasPrefix(lower, pinnedIPv6Prefix):
		rest := account[len(pinnedIPv6Prefix):]
		a, perr := parsePinnedIPv6Hex(rest)
		if perr != nil {
			return netip.Addr{}, true, fmt.Errorf("%w: ip6- expects 32 hex digits without colons, got %q", ErrInvalidPinnedIP, rest)
		}
		return a, true, nil
	case strings.HasPrefix(lower, pinnedIPv4Prefix):
		rest := account[len(pinnedIPv4Prefix):]
		a, perr := netip.ParseAddr(rest)
		if perr != nil {
			return netip.Addr{}, true, fmt.Errorf("%w: ip- expects an IPv4 address, got %q", ErrInvalidPinnedIP, rest)
		}
		a = a.Unmap()
		if !a.Is4() {
			return netip.Addr{}, true, fmt.Errorf("%w: ip- takes IPv4 only; use ip6-<32 hex digits> for IPv6", ErrInvalidPinnedIP)
		}
		return a, true, nil
	default:
		return netip.Addr{}, false, nil
	}
}

func parsePinnedIPv6Hex(s string) (netip.Addr, error) {
	if len(s) != 32 {
		return netip.Addr{}, errors.New("want 32 hex digits")
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return netip.Addr{}, errors.New("want 32 hex digits")
	}
	var raw [16]byte
	copy(raw[:], b)
	// An IPv4-mapped IPv6 address (::ffff:a.b.c.d) is compared as IPv4, matching
	// how egress IPs are stored.
	return netip.AddrFrom16(raw).Unmap(), nil
}
