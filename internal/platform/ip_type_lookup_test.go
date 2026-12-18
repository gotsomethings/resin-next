package platform

import (
	"net/netip"
	"testing"
)

// The dedicated IP-type lookup (Anonymous-IP mmdb) wins over the ASN-org
// keyword classifier.
func TestFilter_IPTypeLookupOverridesASNKeywords(t *testing.T) {
	h := makeHash(`{"type":"ss","server":"7.7.7.41","port":443}`)
	entry := makeFullyRoutableEntry(h, "sub1")

	p := NewPlatform("p-iptype", "IP type", nil, nil)
	// ASN org "Example" would classify as unknown; the lookup decides instead.
	p.ASNLookup = stubASN
	p.IPTypeLookup = func(netip.Addr) (string, bool) { return IPTypeHosting, true }
	p.Policy = Policy{IPTypeFilters: []string{"residential"}}

	rebuildOne(t, p, h, entry)
	if got := p.View().Size(); got != 0 {
		t.Fatalf("hosting lookup must be filtered out of residential, got size %d", got)
	}

	p.IPTypeLookup = func(netip.Addr) (string, bool) { return IPTypeResidential, true }
	rebuildOne(t, p, h, entry)
	if got := p.View().Size(); got != 1 {
		t.Fatalf("residential lookup must pass, got size %d", got)
	}
}

// When the IP-type lookup has no answer, the ASN keyword classifier is used as
// the fallback.
func TestFilter_IPTypeFallsBackToASNWhenLookupMisses(t *testing.T) {
	h := makeHash(`{"type":"ss","server":"7.7.7.42","port":443}`)
	entry := makeFullyRoutableEntry(h, "sub1")

	p := NewPlatform("p-iptype-fallback", "IP type fallback", nil, nil)
	p.ASNLookup = func(netip.Addr) (ASNInfo, bool) {
		return ASNInfo{ASN: 4766, Org: "Korea Telecom"}, true
	}
	p.IPTypeLookup = func(netip.Addr) (string, bool) { return "", false }
	p.Policy = Policy{IPTypeFilters: []string{"residential"}}

	rebuildOne(t, p, h, entry)
	if got := p.View().Size(); got != 1 {
		t.Fatalf("ASN keyword fallback must classify Korea Telecom as residential, got size %d", got)
	}
}

// ip_type is a base dimension: the filter applies even with the advanced master
// switch off (it is an offline per-IP property, not part of the advanced layer).
func TestFilter_IPTypeAppliesWhenAdvancedDisabled(t *testing.T) {
	h := makeHash(`{"type":"ss","server":"7.7.7.43","port":443}`)
	entry := makeFullyRoutableEntry(h, "sub1")

	p := NewPlatform("p-iptype-off", "IP type off", nil, nil)
	p.AdvancedEnabled = false
	p.IPTypeLookup = func(netip.Addr) (string, bool) { return IPTypeHosting, true }
	p.Policy = Policy{IPTypeFilters: []string{"residential"}}

	rebuildOne(t, p, h, entry)
	if got := p.View().Size(); got != 0 {
		t.Fatalf("advanced off must still apply the base IP-type filter, got size %d", got)
	}
}
