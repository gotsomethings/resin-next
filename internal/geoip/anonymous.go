package geoip

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"

	"github.com/oschwald/maxminddb-golang"
)

// AnonymousInfo is a resolved Anonymous-IP record for an IP.
//
// It mirrors the GeoIP2-Anonymous-IP field layout so both the official MaxMind
// database and the open-source compatible build can be read with the same code.
type AnonymousInfo struct {
	IsAnonymous        bool
	IsAnonymousVPN     bool
	IsHostingProvider  bool
	IsPublicProxy      bool
	IsResidentialProxy bool
	IsTorExitNode      bool
}

// Anonymizer reports whether the record carries any anonymizer flag.
func (i AnonymousInfo) Anonymizer() bool {
	return i.IsAnonymous || i.IsAnonymousVPN || i.IsHostingProvider ||
		i.IsPublicProxy || i.IsResidentialProxy || i.IsTorExitNode
}

// AnonymousReader abstracts a MaxMind-compatible Anonymous-IP reader.
type AnonymousReader interface {
	LookupAnonymous(ip netip.Addr) (AnonymousInfo, bool)
	Close() error
}

type anonMMDBReader struct {
	reader *maxminddb.Reader
}

type anonMMDBRecord struct {
	IsAnonymous        bool `maxminddb:"is_anonymous"`
	IsAnonymousVPN     bool `maxminddb:"is_anonymous_vpn"`
	IsHostingProvider  bool `maxminddb:"is_hosting_provider"`
	IsPublicProxy      bool `maxminddb:"is_public_proxy"`
	IsResidentialProxy bool `maxminddb:"is_residential_proxy"`
	IsTorExitNode      bool `maxminddb:"is_tor_exit_node"`
}

func (m *anonMMDBReader) LookupAnonymous(ip netip.Addr) (AnonymousInfo, bool) {
	if m == nil || m.reader == nil || !ip.IsValid() {
		return AnonymousInfo{}, false
	}
	ip = ip.Unmap()
	var rec anonMMDBRecord
	_, ok, err := m.reader.LookupNetwork(net.IP(ip.AsSlice()), &rec)
	if err != nil || !ok {
		return AnonymousInfo{}, false
	}
	return AnonymousInfo{
		IsAnonymous:        rec.IsAnonymous,
		IsAnonymousVPN:     rec.IsAnonymousVPN,
		IsHostingProvider:  rec.IsHostingProvider,
		IsPublicProxy:      rec.IsPublicProxy,
		IsResidentialProxy: rec.IsResidentialProxy,
		IsTorExitNode:      rec.IsTorExitNode,
	}, true
}

func (m *anonMMDBReader) Close() error {
	if m == nil || m.reader == nil {
		return nil
	}
	return m.reader.Close()
}

// OpenAnonymous opens a MaxMind-compatible Anonymous-IP mmdb file.
func OpenAnonymous(path string) (AnonymousReader, error) {
	reader, err := maxminddb.Open(path)
	if err != nil {
		return nil, err
	}
	return &anonMMDBReader{reader: reader}, nil
}

// AnonymousService holds the optional Anonymous-IP database. When the file is
// absent the service stays unloaded and every lookup returns ok=false, so
// callers fall back to the ASN-based classifier.
type AnonymousService struct {
	mu     sync.RWMutex
	reader AnonymousReader
	path   string
	err    string
}

// NewAnonymousService creates an Anonymous-IP service for the given path.
func NewAnonymousService(path string) *AnonymousService {
	return &AnonymousService{path: path}
}

// NewAnonymousServiceWithReader returns an already-loaded service.
func NewAnonymousServiceWithReader(reader AnonymousReader) *AnonymousService {
	return &AnonymousService{reader: reader}
}

var openAnonymousFile = OpenAnonymous

// SetPath retargets the service at another database file.
func (s *AnonymousService) SetPath(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.path = path
	s.mu.Unlock()
}

// Path reports the configured database path.
func (s *AnonymousService) Path() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.path
}

// Load opens the configured database. Safe to call again to reload.
func (s *AnonymousService) Load() error {
	if s == nil {
		return nil
	}
	path := s.Path()
	if path == "" {
		s.mu.Lock()
		s.err = "anonymous_db_not_configured"
		s.mu.Unlock()
		return nil
	}
	if _, statErr := os.Stat(path); statErr != nil {
		s.mu.Lock()
		s.err = "anonymous_db_missing"
		s.mu.Unlock()
		return nil
	}
	reader, err := openAnonymousFile(path)
	if err != nil {
		s.mu.Lock()
		s.err = fmt.Sprintf("anonymous_db_open_failed: %v", err)
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	old := s.reader
	s.reader = reader
	s.err = ""
	s.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

// Lookup resolves an IP to its Anonymous-IP record. ok=false means the IP is
// not covered by the database (or the database is not loaded).
func (s *AnonymousService) Lookup(ip netip.Addr) (AnonymousInfo, bool) {
	if s == nil {
		return AnonymousInfo{}, false
	}
	s.mu.RLock()
	r := s.reader
	s.mu.RUnlock()
	if r == nil {
		return AnonymousInfo{}, false
	}
	return r.LookupAnonymous(ip)
}

// Status reports whether a database is loaded, the configured path and the
// last load error.
func (s *AnonymousService) Status() (loaded bool, path string, lastErr string) {
	if s == nil {
		return false, "", "anonymous_db_not_configured"
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.reader != nil, s.path, s.err
}

// Close releases the database handle.
func (s *AnonymousService) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	r := s.reader
	s.reader = nil
	s.mu.Unlock()
	if r != nil {
		_ = r.Close()
	}
}
