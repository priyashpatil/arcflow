// Package filter holds the operator's publishing filters. A filtered item is
// dropped before aggregation and only counted.
package filter

import (
	"fmt"
	"strconv"
	"strings"
)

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
