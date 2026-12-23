// Package ports reads Docker published ports, so a connection to a host
// address and published port resolves to the container behind it, and the
// mapping replaces the proxy listening on that port.
package ports

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Mapping is one published port.
type Mapping struct {
	Proto         string
	HostAddr      netip.Addr // unspecified binds every host address
	HostPort      uint16
	ContainerPort uint16
	Workload      string
}

// Docker is a container's NetworkSettings.Ports from the inspect API, such
// as {"80/tcp": [{"HostIp": "0.0.0.0", "HostPort": "8080"}]}.
type Docker map[string][]struct{ HostIp, HostPort string }

// FromDocker returns workload's published TCP and UDP ports.
func FromDocker(p Docker, workload string) []Mapping {
	var ms []Mapping
	for spec, bindings := range p {
		port, proto, _ := strings.Cut(spec, "/")
		cport, err := strconv.ParseUint(port, 10, 16)
		if err != nil || (proto != contract.ProtoTCP && proto != contract.ProtoUDP) {
			continue
		}
		for _, b := range bindings {
			hport, err := strconv.ParseUint(b.HostPort, 10, 16)
			if err != nil {
				continue
			}
			addr := netip.IPv4Unspecified()
			if b.HostIp != "" {
				if addr, err = netip.ParseAddr(b.HostIp); err != nil {
					continue
				}
			}
			ms = append(ms, Mapping{Proto: proto, HostAddr: addr.Unmap(), HostPort: uint16(hport), ContainerPort: uint16(cport), Workload: workload})
		}
	}
	return ms
}

// Lookup returns the mapping serving proto connections to the host address
// addr and port.
func Lookup(ms []Mapping, proto string, addr netip.Addr, port uint16) (Mapping, bool) {
	for _, m := range ms {
		if m.Proto == proto && m.HostPort == port && (m.HostAddr.IsUnspecified() || m.HostAddr == addr) {
			return m, true
		}
	}
	return Mapping{}, false
}
