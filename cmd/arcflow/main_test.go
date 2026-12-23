package main

import (
	"slices"
	"testing"
)

func TestIconOrigins(t *testing.T) {
	got, err := origins("https://cdn.jsdelivr.net/gh/x/svg", []string{"https://Icons.example.com/", "https:"})
	if want := []string{"https://cdn.jsdelivr.net", "https://icons.example.com", "https:"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("origins = %v, %v; want %v", got, err, want)
	}
	if got, _ := origins("/icons", nil); len(got) != 0 {
		t.Errorf("a same-server icon base added %v", got)
	}
	for _, bad := range []string{"https://icons.example.com/svg", "https://*.example.com"} {
		if _, err := origins("", []string{bad}); err == nil {
			t.Errorf("origin %q was accepted", bad)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	got, err := prefixes([]string{"10.0.0.5", "172.16.0.0/12", "fd00::1"})
	if err != nil || len(got) != 3 || got[0].String() != "10.0.0.5/32" || got[2].String() != "fd00::1/128" {
		t.Errorf("prefixes = %v, %v", got, err)
	}
	if _, err := prefixes([]string{"proxy.internal"}); err == nil {
		t.Error("a host name was accepted")
	}
}
