package api

import (
	"net/netip"
	"testing"
)

func TestRemoteIP(t *testing.T) {
	s := &Server{cfg: Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}}}
	for _, tc := range []struct{ peer, xff, want string }{
		{"10.0.0.2:5000", "203.0.113.7", "203.0.113.7"},
		{"10.0.0.2:5000", "198.51.100.1, 203.0.113.7, 10.0.0.3", "203.0.113.7"}, // a client-set leftmost hop is ignored
		{"192.0.2.9:5000", "203.0.113.7", "192.0.2.9"},                          // an untrusted peer cannot claim an address
		{"10.0.0.2:5000", "", "10.0.0.2"},
		{"10.0.0.2:5000", "10.0.0.3", "10.0.0.2"},
		{"10.0.0.2:5000", "not-an-ip", "10.0.0.2"},
	} {
		if got := s.remoteIP(tc.peer, tc.xff); got != tc.want {
			t.Errorf("remoteIP(%s, %q) = %s, want %s", tc.peer, tc.xff, got, tc.want)
		}
	}
}
