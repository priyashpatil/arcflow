// Package filter holds the operator's publishing filters. A filtered item is
// dropped before aggregation and only counted.
package filter

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Set is every publishing filter. Empty includes allow everything; an
// exclude always wins.
type Set struct {
	Ports                              Ports
	AddressInclude, AddressExclude     []netip.Prefix
	InterfaceInclude, InterfaceExclude *regexp.Regexp // nil when unset
	WorkloadInclude, WorkloadExclude   *regexp.Regexp
	NetnsExclude                       *regexp.Regexp // workload keys whose private namespace to drop
}

// Address reports whether a may be published. An unspecified address, as
// in a listener on 0.0.0.0, names no network and always passes.
func (s Set) Address(a netip.Addr) bool {
	if a.IsUnspecified() {
		return true
	}
	return allowed(s.AddressInclude, s.AddressExclude, func(p netip.Prefix) bool { return p.Contains(a) })
}

// Interface reports whether a host interface's addresses may be published.
func (s Set) Interface(name string) bool {
	return matches(s.InterfaceInclude, s.InterfaceExclude, name)
}

// Workload reports whether a workload key may be published.
func (s Set) Workload(key string) bool { return matches(s.WorkloadInclude, s.WorkloadExclude, key) }

// Netns reports whether a private namespace whose workloads are keys may be
// published.
func (s Set) Netns(keys map[string]bool) bool {
	for k := range keys {
		if s.NetnsExclude != nil && s.NetnsExclude.MatchString(k) {
			return false
		}
	}
	return true
}

func matches(include, exclude *regexp.Regexp, s string) bool {
	return (exclude == nil || !exclude.MatchString(s)) && (include == nil || include.MatchString(s))
}

func allowed[T any](include, exclude []T, match func(T) bool) bool {
	for _, x := range exclude {
		if match(x) {
			return false
		}
	}
	for _, x := range include {
		if match(x) {
			return true
		}
	}
	return len(include) == 0
}

// ParsePrefixes parses "10.0.0.0/8,192.168.1.5". A bare address is a
// single-address prefix.
func ParsePrefixes(s string) ([]netip.Prefix, error) {
	var ps []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			a, aerr := netip.ParseAddr(part)
			if aerr != nil {
				return nil, fmt.Errorf("invalid CIDR %q", part)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		ps = append(ps, p.Masked())
	}
	return ps, nil
}

// ParseRegexp compiles a filter pattern; an empty one is nil.
func ParseRegexp(s string) (*regexp.Regexp, error) {
	if s == "" {
		return nil, nil
	}
	return regexp.Compile(s)
}

// Ports is a set of excluded listening ports and port ranges.
type Ports [][2]uint16

// ParsePorts parses "53,8000-8100". An empty string excludes nothing.
func ParsePorts(s string) (Ports, error) {
	var p Ports
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		if !isRange {
			hi = lo
		}
		a, err1 := strconv.ParseUint(lo, 10, 16)
		b, err2 := strconv.ParseUint(hi, 10, 16)
		if err1 != nil || err2 != nil || a > b {
			return nil, fmt.Errorf("invalid port or range %q", part)
		}
		p = append(p, [2]uint16{uint16(a), uint16(b)})
	}
	return p, nil
}

// Excludes reports whether port is filtered.
func (p Ports) Excludes(port uint16) bool {
	for _, r := range p {
		if port >= r[0] && port <= r[1] {
			return true
		}
	}
	return false
}
