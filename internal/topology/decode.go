// Package topology decodes exporter series, per contract version, into the
// hosts, workloads, and connections the store writes as node and edge rows.
package topology

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/priyashpatil/arcflow/internal/promql"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Structure is everything one structure poll saw.
type Structure struct {
	Hosts     []Host
	Workloads []Workload
	Conns     []Conn
	Targets   []Target // scrape targets that are not exporters: device candidates
	Triggers  []HostWorkload // workloads an enabled timer starts
	Running   []HostWorkload // workloads with a process, sockets or not
	Skipped   []string // hosts whose contract version this server cannot read
}

// Host is one exporter.
type Host struct {
	Network, Name, Instance string
	Addrs                   []string          // network-scope addresses
	Ifaces                  map[string]string // interface by address
	Subnets                 map[string]string // subnet by address, when the exporter reports it
	Attrs                   map[string]string
}

// Workload is one workload on one host.
type Workload struct {
	Network, Host, Key, Kind, Group, Role, Name, Image string
	Endpoints                                          []string // <network>/<ip>/<proto>/<port>
}

// Conn is one aggregated connection series as the exporter reported it.
type Conn struct {
	Network, Host, Workload, Proto, Direction, Peer, PeerHost string
	Port                                                      int
	// PeerDomain is the registered domain an outbound public peer was
	// dialed by, and PeerNames the full names under it, joined by ", ".
	PeerDomain, PeerNames string
	// Via is the interface of the host address an outbound IP peer is,
	// such as wg0, when one host in the poll has that address.
	Via string
	// Client is the kind of client an inbound or forwarded series comes
	// from, for the clients node it links: internet, vpn, or the name of
	// an exporter's fold rule. Empty for a client inside the network.
	Client string
}

// HostWorkload is one of a host's workloads, as a fact about it reports.
type HostWorkload struct {
	Network, Host, Workload string
}

// Target is one `up` target.
type Target struct {
	Address, Job, Instance string
}

// Caps on one structure poll; a poll over either fails and writes nothing.
const (
	MaxHosts     = 5_000
	MaxWorkloads = 50_000
)

// Series selects metric with matchers and the datasource's selector sel,
// the inside of braces such as job="arcflow-exporter"; empty adds nothing.
func Series(metric, sel string, matchers ...string) string {
	if sel != "" {
		matchers = append(matchers, sel)
	}
	if len(matchers) == 0 {
		return metric
	}
	return metric + "{" + strings.Join(matchers, ",") + "}"
}

// structureQueries are the queries the structure poll runs, all at one
// evaluation time. up comes from the scraper, not from targets, so sel does
// not apply to it.
func structureQueries(sel string) map[string]string {
	return map[string]string{
		"info":      Series(contract.ExporterInfo, sel),
		"addresses": Series(contract.HostAddress, sel, `scope="network"`),
		"workloads": Series(contract.WorkloadInfo, sel),
		"triggers":  Series(contract.WorkloadTrigger, sel),
		"running":   Series(contract.WorkloadRunning, sel),
		"listeners": Series(contract.Listener, sel, `netns="host"`),
		"mappings":  Series(contract.PortMapping, sel),
		"conns": `max by (network, host, workload, proto, direction, peer, peer_host, peer_domain, port) (max_over_time(` +
			Series(contract.Connections, sel) + `[5m])) > 0 or max by (network, host, workload, proto, direction, peer, peer_host, peer_domain, port) (increase(` +
			Series(contract.ConnectionBytes, sel) + `[5m])) > 0`,
		"names": `max by (network, peer, peer_domain, name) (max_over_time(` + Series(contract.PeerName, sel) + `[5m]))`,
		"unix":  `max by (network, host, workload, peer) (max_over_time(` + Series(contract.UnixConnections, sel) + `[5m])) > 0`,
		"up":    `up`,
	}
}

// Querier runs instant queries; *promql.Client implements it.
type Querier interface {
	Query(ctx context.Context, expr string, t time.Time) ([]promql.Sample, error)
	Selector() string
}

// Poll runs the structure queries at t and decodes them. Any failed query
// fails the poll, so a partial poll writes nothing.
func Poll(ctx context.Context, q Querier, t time.Time) (Structure, error) {
	res := map[string][]promql.Sample{}
	for name, expr := range structureQueries(q.Selector()) {
		s, err := q.Query(ctx, expr, t)
		if err != nil {
			return Structure{}, fmt.Errorf("structure query %s: %w", name, err)
		}
		res[name] = s
	}
	s := Decode(res)
	if len(s.Hosts) > MaxHosts {
		return Structure{}, fmt.Errorf("%d hosts, more than the %d one datasource may report; narrow its series selector", len(s.Hosts), MaxHosts)
	}
	if len(s.Workloads) > MaxWorkloads {
		return Structure{}, fmt.Errorf("%d workloads, more than the %d one datasource may report; narrow its series selector", len(s.Workloads), MaxWorkloads)
	}
	return s, nil
}

// labelsOfHost are the exporter's own labels; every other label on its info
// series came from the user's scrape config and becomes a host attribute.
var labelsOfHost = map[string]bool{
	"__name__": true, contract.LabelContract: true, contract.LabelVersion: true,
	contract.LabelMode: true, contract.LabelHost: true, contract.LabelNetwork: true,
}

// Decode turns the structure query results into a Structure.
func Decode(res map[string][]promql.Sample) Structure {
	var s Structure
	type hostID struct{ network, name string }
	hosts := map[hostID]*Host{}
	exporterInstances := map[string]bool{}
	for _, r := range res["info"] {
		l := r.Labels
		id := hostID{l[contract.LabelNetwork], l[contract.LabelHost]}
		if id.network == "" || id.name == "" {
			continue
		}
		if l[contract.LabelContract] != contract.Version {
			s.Skipped = append(s.Skipped, id.network+"/"+id.name+" ("+l[contract.LabelContract]+")")
			continue
		}
		h := &Host{Network: id.network, Name: id.name, Instance: l["instance"], Attrs: map[string]string{}}
		for k, v := range l {
			if !labelsOfHost[k] && v != "" {
				h.Attrs[k] = v
			}
		}
		h.Attrs["contract"] = l[contract.LabelContract]
		h.Attrs["exporter_version"] = l[contract.LabelVersion]
		hosts[id] = h
		exporterInstances[l["instance"]] = true
	}
	for _, r := range res["addresses"] {
		l := r.Labels
		if h := hosts[hostID{l[contract.LabelNetwork], l[contract.LabelHost]}]; h != nil {
			if a, err := netip.ParseAddr(l[contract.LabelAddress]); err == nil && !a.IsLoopback() {
				h.Addrs = append(h.Addrs, a.Unmap().String())
				if h.Ifaces == nil {
					h.Ifaces = map[string]string{}
				}
				h.Ifaces[a.Unmap().String()] = l[contract.LabelInterface]
				if p, err := netip.ParsePrefix(l[contract.LabelPrefix]); err == nil && p.Contains(a.Unmap()) {
					if h.Subnets == nil {
						h.Subnets = map[string]string{}
					}
					h.Subnets[a.Unmap().String()] = p.Masked().String()
				}
			}
		}
	}
	// ifaceOf is the interface of each address exactly one host has; ""
	// for one that several share, such as a default bridge.
	ifaceOf := map[string]string{}
	for _, h := range hosts {
		slices.Sort(h.Addrs)
		h.Addrs = slices.Compact(h.Addrs)
		for _, a := range h.Addrs {
			if _, shared := ifaceOf[a]; shared {
				ifaceOf[a] = ""
			} else {
				ifaceOf[a] = h.Ifaces[a]
			}
		}
	}

	type wlID struct{ network, host, key string }
	wls := map[wlID]*Workload{}
	for _, r := range res["workloads"] {
		l := r.Labels
		id := wlID{l[contract.LabelNetwork], l[contract.LabelHost], l[contract.LabelWorkload]}
		if hosts[hostID{id.network, id.host}] == nil || id.key == "" {
			continue
		}
		wls[id] = &Workload{
			Network: id.network, Host: id.host, Key: id.key,
			Kind: l[contract.LabelKind], Group: l[contract.LabelGroup], Role: l[contract.LabelRole],
			Name: l[contract.LabelName], Image: l[contract.LabelImage],
		}
	}
	// endpoint adds a reachable address to a workload; a wildcard expands to
	// each network-scope address of its host.
	endpoint := func(network, host, workload, addr, proto, port string) {
		w, h := wls[wlID{network, host, workload}], hosts[hostID{network, host}]
		if w == nil || h == nil {
			return
		}
		a, err := netip.ParseAddr(addr)
		if err != nil {
			return
		}
		a = a.Unmap()
		for _, ha := range h.Addrs {
			hip := netip.MustParseAddr(ha)
			if (a.IsUnspecified() && (a.Is6() || hip.Is4())) || a == hip {
				w.Endpoints = append(w.Endpoints, network+"/"+ha+"/"+proto+"/"+port)
			}
		}
	}
	for _, r := range res["listeners"] {
		l := r.Labels
		endpoint(l[contract.LabelNetwork], l[contract.LabelHost], l[contract.LabelWorkload],
			l[contract.LabelAddress], l[contract.LabelProto], l[contract.LabelPort])
	}
	for _, r := range res["mappings"] {
		l := r.Labels
		endpoint(l[contract.LabelNetwork], l[contract.LabelHost], l[contract.LabelWorkload],
			l[contract.LabelHostAddress], l[contract.LabelProto], l[contract.LabelHostPort])
	}

	// Every exporter host address, so a server's inbound series from a client
	// that has its own exporter is left to that client's outbound series.
	exporterAddrs := map[string]bool{}
	for _, h := range hosts {
		for _, a := range h.Addrs {
			exporterAddrs[h.Network+"/"+a] = true
		}
	}
	names := map[[3]string][]string{} // network, peer, domain -> names
	for _, r := range res["names"] {
		l := r.Labels
		k := [3]string{l[contract.LabelNetwork], l[contract.LabelPeer], l[contract.LabelPeerDomain]}
		names[k] = append(names[k], l[contract.LabelName])
	}
	for _, r := range res["conns"] {
		l := r.Labels
		c := Conn{
			Network: l[contract.LabelNetwork], Host: l[contract.LabelHost], Workload: l[contract.LabelWorkload],
			Proto: l[contract.LabelProto], Direction: l[contract.LabelDirection],
			Peer: l[contract.LabelPeer], PeerHost: l[contract.LabelPeerHost], PeerDomain: l[contract.LabelPeerDomain],
		}
		if c.PeerDomain != "" {
			c.PeerNames = strings.Join(slices.Compact(slices.Sorted(slices.Values(names[[3]string{c.Network, c.Peer, c.PeerDomain}]))), ", ")
		}
		port, err := strconv.Atoi(l[contract.LabelPort])
		// A forwarded series' workload is the client group that sent it.
		forwarded := c.Direction == contract.DirectionForwarded
		known := wls[wlID{c.Network, c.Host, c.Workload}] != nil ||
			forwarded && hosts[hostID{c.Network, c.Host}] != nil && PeerForm(c.Workload) == PeerClients && PeerForm(c.Peer) == PeerIP
		// A protocol outside the contract would fail the whole write.
		if err != nil || !known || c.Peer == "" || (c.Proto != "tcp" && c.Proto != "udp") {
			continue
		}
		c.Port = port
		if c.Direction == contract.DirectionOutbound && PeerForm(c.Peer) == PeerIP {
			c.Via = ifaceOf[c.Peer]
		}
		if c.Direction == contract.DirectionInbound {
			if PeerForm(c.Peer) == PeerWorkload || exporterAddrs[c.Network+"/"+c.Peer] {
				continue
			}
			c.Client = clientOf(c.Peer, hosts[hostID{c.Network, c.Host}])
		}
		if forwarded {
			c.Client = clientOf(c.Workload, nil)
		}
		s.Conns = append(s.Conns, c)
	}
	s.Conns = dropRelayed(s.Conns, slices.Collect(maps.Values(hosts)))
	for _, r := range res["unix"] {
		if c := UnixConn(r.Labels); wls[wlID{c.Network, c.Host, c.Workload}] != nil && c.Peer != "" {
			s.Conns = append(s.Conns, c)
		}
	}
	zones(slices.Collect(maps.Values(hosts)), s.Conns)

	for _, r := range res["up"] {
		inst := r.Labels["instance"]
		if exporterInstances[inst] {
			continue
		}
		if addr := InstanceAddr(inst); addr != "" {
			s.Targets = append(s.Targets, Target{Address: addr, Job: r.Labels["job"], Instance: inst})
		}
	}

	for q, dst := range map[string]*[]HostWorkload{"triggers": &s.Triggers, "running": &s.Running} {
		for _, r := range res[q] {
			l := r.Labels
			if hw := (HostWorkload{l[contract.LabelNetwork], l[contract.LabelHost], l[contract.LabelWorkload]}); hosts[hostID{hw.Network, hw.Host}] != nil && hw.Workload != "" {
				*dst = append(*dst, hw)
			}
		}
		slices.SortFunc(*dst, func(a, b HostWorkload) int {
			return strings.Compare(a.Network+"/"+a.Host+"/"+a.Workload, b.Network+"/"+b.Host+"/"+b.Workload)
		})
	}

	for _, h := range hosts {
		s.Hosts = append(s.Hosts, *h)
	}
	for _, w := range wls {
		slices.Sort(w.Endpoints)
		w.Endpoints = slices.Compact(w.Endpoints)
		s.Workloads = append(s.Workloads, *w)
	}
	slices.SortFunc(s.Hosts, func(a, b Host) int { return strings.Compare(a.Network+"/"+a.Name, b.Network+"/"+b.Name) })
	slices.SortFunc(s.Workloads, func(a, b Workload) int {
		return strings.Compare(a.Network+"/"+a.Key+"/"+a.Host, b.Network+"/"+b.Key+"/"+b.Host)
	})
	return s
}

// zones sets each host's zone attribute: the subnet it shares with another
// host when traffic between hosts flows over that subnet, as when one
// dials the other's address on it. A subnet hosts share but never talk
// over, such as a provider's public range, makes no zone. A host on
// several zones joins the one most of its links run over.
func zones(hosts []*Host, conns []Conn) {
	byName := map[string]*Host{}
	owner := map[string]*Host{} // network/address -> the one host that has it
	for _, h := range hosts {
		byName[h.Network+"/"+h.Name] = h
		for _, a := range h.Addrs {
			k := h.Network + "/" + a
			if _, shared := owner[k]; shared {
				owner[k] = nil
			} else {
				owner[k] = h
			}
		}
	}
	// on reports whether h has an address in subnet.
	on := func(h *Host, subnet string) bool {
		for _, s := range h.Subnets {
			if s == subnet {
				return true
			}
		}
		return false
	}
	type zone struct{ network, subnet string }
	used := map[zone]bool{}
	links := map[*Host]map[string]int{} // host -> subnet -> links over it
	for _, c := range conns {
		if c.Direction != contract.DirectionOutbound || PeerForm(c.Peer) != PeerIP {
			continue
		}
		from, to := byName[c.Network+"/"+c.Host], owner[c.Network+"/"+c.Peer]
		if from == nil || to == nil || from == to {
			continue
		}
		subnet := to.Subnets[c.Peer]
		if subnet == "" || !on(from, subnet) {
			continue
		}
		used[zone{c.Network, subnet}] = true
		for _, h := range []*Host{from, to} {
			if links[h] == nil {
				links[h] = map[string]int{}
			}
			links[h][subnet]++
		}
	}
	members := map[zone]int{}
	for _, h := range hosts {
		for _, s := range slices.Compact(slices.Sorted(maps.Values(h.Subnets))) {
			members[zone{h.Network, s}]++
		}
	}
	pick := map[*Host]string{}
	for _, h := range hosts {
		best := ""
		for _, s := range slices.Compact(slices.Sorted(maps.Values(h.Subnets))) {
			z := zone{h.Network, s}
			if !used[z] || members[z] < 2 {
				continue
			}
			if best == "" || links[h][s] > links[h][best] ||
				(links[h][s] == links[h][best] && members[z] > members[zone{h.Network, best}]) {
				best = s
			}
		}
		if best != "" {
			pick[h] = best
		}
	}
	// A zone its members all left for another is no zone.
	picked := map[zone]int{}
	for h, s := range pick {
		picked[zone{h.Network, s}]++
	}
	for h, s := range pick {
		if picked[zone{h.Network, s}] >= 2 {
			h.Attrs["zone"] = s
		}
	}
}

// UnixConn reads a Unix connection series as a connection from the client to
// its peer workload on the same host; Unix links have no port.
func UnixConn(l map[string]string) Conn {
	return Conn{
		Network: l[contract.LabelNetwork], Host: l[contract.LabelHost], Workload: l[contract.LabelWorkload],
		Proto: "unix", Direction: contract.DirectionOutbound, Peer: l[contract.LabelPeer], PeerHost: l[contract.LabelHost],
	}
}

// Peer forms of the contract's `peer` label.
const (
	PeerPublic   = "public"
	PeerWorkload = "workload"
	PeerIP       = "ip"
	PeerNet      = "net"
	PeerClients  = "clients"
)

// PeerForm classifies a peer label value.
func PeerForm(peer string) string {
	switch {
	case peer == contract.PeerPublic:
		return PeerPublic
	case strings.HasPrefix(peer, contract.PeerClients):
		return PeerClients
	case isPrefix(peer):
		return PeerNet
	case strings.Contains(peer, "/"):
		return PeerWorkload
	default:
		return PeerIP
	}
}

func isPrefix(s string) bool {
	_, err := netip.ParsePrefix(s)
	return err == nil
}

// InstanceAddr returns the IP in an `instance` label ("10.0.0.5:9100",
// "[fd00::1]:9100"), or "" when it is a name.
func InstanceAddr(instance string) string {
	host := instance
	if ap, err := netip.ParseAddrPort(instance); err == nil {
		return ap.Addr().Unmap().String()
	}
	if i := strings.LastIndexByte(instance, ':'); i > 0 && !strings.Contains(instance[:i], ":") {
		host = instance[:i]
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().String()
	}
	return ""
}

// clientOf is the kind of client an inbound peer is: a client group by its
// fold rule's name, where vpn-clients and internet-clients are the vpn and
// internet kinds; internet for a public peer; vpn for an address in the
// carrier-grade NAT range VPN meshes use or on a subnet of the receiving
// host's tunnel interface; else "", a client inside the network.
func clientOf(peer string, h *Host) string {
	switch PeerForm(peer) {
	case PeerClients:
		name := strings.TrimPrefix(peer, contract.PeerClients)
		if kind, ok := strings.CutSuffix(name, "-clients"); ok && (kind == "vpn" || kind == "internet") {
			return kind
		}
		return name
	case PeerPublic:
		return "internet"
	case PeerIP:
		a, err := netip.ParseAddr(peer)
		if err != nil {
			return ""
		}
		if cgnat.Contains(a.Unmap()) {
			return "vpn"
		}
		if h != nil {
			for addr, subnet := range h.Subnets {
				if p, err := netip.ParsePrefix(subnet); err == nil && tunnel.MatchString(h.Ifaces[addr]) && p.Contains(a.Unmap()) {
					return "vpn"
				}
			}
		}
	}
	return ""
}

var (
	cgnat  = netip.MustParsePrefix("100.64.0.0/10")
	tunnel = regexp.MustCompile(`^(wg|wt|tun|tailscale|zt|nebula)`)
)

// dropRelayed drops a forwarded series whose destination host reports the
// same clients itself, as an inbound series on that port: a router that
// passes the clients' addresses on would otherwise count them twice.
func dropRelayed(conns []Conn, hosts []*Host) []Conn {
	owner := map[string]string{} // network/address -> host
	for _, h := range hosts {
		for _, a := range h.Addrs {
			owner[h.Network+"/"+a] = h.Name
		}
	}
	type seen struct {
		network, host, client string
		port                  int
	}
	reported := map[seen]bool{}
	for _, c := range conns {
		if c.Direction == contract.DirectionInbound && c.Client != "" {
			reported[seen{c.Network, c.Host, c.Client, c.Port}] = true
		}
	}
	return slices.DeleteFunc(conns, func(c Conn) bool {
		h := owner[c.Network+"/"+c.Peer]
		return c.Direction == contract.DirectionForwarded && h != "" && reported[seen{c.Network, h, c.Client, c.Port}]
	})
}
