// Package registry turns collector samples into contract v1alpha1 metrics:
// it names each socket's workload, classifies its direction and peer,
// aggregates per workload, peer, and port, accumulates byte counters that
// never reset while the exporter runs, and bounds cardinality.
package registry

import (
	"cmp"
	"io"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/priyashpatil/arcflow/internal/exporter/collect"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
	"github.com/priyashpatil/arcflow/internal/exporter/ports"
	"github.com/priyashpatil/arcflow/internal/exporter/workload"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Options are the publishing choices from the exporter's flags.
type Options struct {
	Host, Network, Version string
	PublicPeers            bool // keep outbound public addresses
	Filter                 filter.Set
	MaxSeries, MaxPeers    int // per host and per workload; zero is unlimited
}

const (
	// A connection key with no open socket or flow and no byte change for
	// this long is forgotten, so keys from past peers do not pile up. Its
	// series disappear; if the peer returns, its counters start again from
	// zero as a new series, long after Prometheus marked the old one stale.
	staleAfter = time.Hour
	// A dropped peer returns only when its traffic beats a kept one's by
	// this factor.
	hysteresis = 1.2
	// How much of a peer's traffic score each sample replaces.
	scoreWeight = 0.3
)

// collectorAddresses counts filtered host addresses.
const collectorAddresses = "addresses"

// connKey is one aggregated connection series; proto is collect.Unix for
// Unix sockets, which use path and leave direction and port empty.
type connKey struct {
	workload, proto, direction, peer, peerHost, path string
	port                                             uint16
}

type listenerKey struct {
	workload, proto string
	addr            netip.Addr
	port            uint16
	host            bool // in the host's namespace
}

type unixListenerKey struct{ workload, path string }

// sockKey is a TCP socket by cookie, or a conntrack flow by its tuple.
type sockKey struct {
	ns, cookie uint64
	src, dst   netip.AddrPort
}

// endpoint is a local client endpoint; ns is 0 unless the address is
// loopback, which only its own namespace reaches.
type endpoint struct {
	ns uint64
	ap netip.AddrPort
}

// Registry holds the accumulated state. Update and WriteTo may run
// concurrently.
type Registry struct {
	opt Options
	now func() time.Time

	mu            sync.Mutex
	addrs         []collect.Addr
	workloads     map[string]workload.Workload
	workloadSeen  map[string]time.Time
	listeners     map[listenerKey]bool
	unixListeners map[unixListenerKey]bool
	mappings      []ports.Mapping
	conns         map[connKey]int        // open connections or flows at the last sample
	bytes         map[connKey]*[2]uint64 // sent, received; never reset
	active        map[connKey]time.Time  // last open connection or byte change
	score         map[connKey]float64    // recent traffic, ranks peers for the caps
	kept          map[connKey]bool       // published under the caps
	dropped       map[connKey]bool       // truncated by the caps
	last          map[sockKey][2]uint64  // per open socket or flow, counts already added
	errors        map[string]uint64      // per collector
	filtered      map[string]uint64      // per collector
	truncated     map[string]uint64      // per collector
}

// New returns an empty registry.
func New(opt Options) *Registry {
	return &Registry{
		opt:           opt,
		now:           time.Now,
		workloads:     map[string]workload.Workload{},
		workloadSeen:  map[string]time.Time{},
		listeners:     map[listenerKey]bool{},
		unixListeners: map[unixListenerKey]bool{},
		conns:         map[connKey]int{},
		bytes:         map[connKey]*[2]uint64{},
		active:        map[connKey]time.Time{},
		score:         map[connKey]float64{},
		kept:          map[connKey]bool{},
		dropped:       map[connKey]bool{},
		last:          map[sockKey][2]uint64{},
		errors:        map[string]uint64{},
		filtered:      map[string]uint64{},
		truncated:     map[string]uint64{},
	}
}

// Error counts a failure in collector.
func (r *Registry) Error(collector string) {
	r.mu.Lock()
	r.errors[collector]++
	r.mu.Unlock()
}

type sock struct {
	proto     string
	addr      netip.Addr
	port      uint16
	workload  string
	pid       int
	connected bool
}

// Update applies one sample. resolve names a PID's workload; it is called
// before the lock is taken, since it may call the container runtime.
func (r *Registry) Update(s collect.Snapshot, resolve func(pid int) (workload.Workload, error)) {
	f := r.opt.Filter
	named := map[int]workload.Workload{}
	resolveErrs := 0
	owner := func(inode uint32) (int, workload.Workload, bool) {
		pid, ok := s.Owners[inode]
		if !ok || inode == 0 {
			return 0, workload.Workload{}, false
		}
		w, ok := named[pid]
		if !ok {
			var err error
			if w, err = resolve(pid); err != nil {
				resolveErrs++
			}
			named[pid] = w
		}
		return pid, w, true
	}

	// Pass 1: listeners, address owners, local client endpoints, and
	// published ports.
	listeners := map[uint64][]sock{}  // namespace -> TCP listeners and unconnected UDP sockets
	udpSocks := map[uint64][]sock{}   // namespace -> UDP sockets
	addrNS := map[netip.Addr]uint64{} // non-loopback address -> namespace
	endpoints := map[endpoint]int{}   // TCP client endpoint -> PID
	unixByInode := map[uint32]collect.UnixSocket{}
	badAddrs := map[netip.Addr]bool{} // on a filtered host interface
	var hostNS uint64
	endpointKey := func(ns uint64, ap netip.AddrPort) endpoint {
		if !ap.Addr().IsLoopback() {
			ns = 0
		}
		return endpoint{ns, ap}
	}
	var hostAddrs []collect.Addr
	filtered := map[string]int{}
	for _, ns := range s.Namespaces {
		if ns.Host {
			hostNS = ns.Inode
		}
		for _, a := range ns.Addrs {
			if !a.IP.IsLoopback() {
				addrNS[a.IP] = ns.Inode
			}
			if !ns.Host {
				continue
			}
			if !f.Interface(a.Interface) {
				badAddrs[a.IP] = true
			}
			if f.Interface(a.Interface) && f.Address(a.IP) {
				hostAddrs = append(hostAddrs, a)
			} else {
				filtered[collectorAddresses]++
			}
		}
		for _, so := range ns.Sockets {
			pid, w, ok := owner(so.Inode)
			if !ok {
				continue
			}
			if so.State == collect.StateListen {
				listeners[ns.Inode] = append(listeners[ns.Inode], sock{contract.ProtoTCP, so.Local.Addr(), so.Local.Port(), w.Key, pid, false})
			} else {
				endpoints[endpointKey(ns.Inode, so.Local)] = pid
			}
		}
		for _, so := range ns.UDP {
			pid, w, ok := owner(so.Inode)
			if !ok || so.Local.Port() == 0 {
				continue
			}
			u := sock{contract.ProtoUDP, so.Local.Addr(), so.Local.Port(), w.Key, pid, so.State == collect.StateEstablished}
			udpSocks[ns.Inode] = append(udpSocks[ns.Inode], u)
			if !u.connected {
				listeners[ns.Inode] = append(listeners[ns.Inode], u)
			}
		}
		for _, u := range ns.Unix {
			unixByInode[u.Inode] = u
		}
	}

	var mappings []ports.Mapping
	published := map[string]bool{} // workloads with a published port
	for _, w := range named {
		mappings = append(mappings, w.Ports...)
		if len(w.Ports) > 0 {
			published[w.Key] = true
		}
	}
	slices.SortFunc(mappings, func(a, b ports.Mapping) int {
		return cmp.Or(strings.Compare(a.Proto, b.Proto), cmp.Compare(a.HostPort, b.HostPort),
			a.HostAddr.Compare(b.HostAddr), strings.Compare(a.Workload, b.Workload), cmp.Compare(a.ContainerPort, b.ContainerPort))
	})
	mappings = slices.Compact(mappings) // every process of a container carries them
	mapped := func(proto string, ns uint64, local netip.AddrPort) bool {
		_, ok := ports.Lookup(mappings, proto, local.Addr(), local.Port())
		return ok && ns == hostNS
	}
	// Proxies (docker-proxy, OrbStack's agent) listen on published ports
	// in the host namespace and relay to the container; the mapping
	// replaces them, so their relayed legs are not reported.
	proxies := map[int]bool{}
	for _, l := range listeners[hostNS] {
		if mapped(l.proto, hostNS, netip.AddrPortFrom(l.addr, l.port)) {
			proxies[l.pid] = true
		}
	}

	addrOK := func(a netip.Addr) bool { return f.Address(a) && !badAddrs[a] }
	listening := func(proto string, ns uint64, ap netip.AddrPort) (sock, bool) {
		for _, l := range listeners[ns] {
			if l.proto == proto && l.port == ap.Port() && (l.addr == ap.Addr() || l.addr.IsUnspecified()) {
				return l, true
			}
		}
		return sock{}, false
	}
	// nsOf is the namespace an address seen from ns lives in.
	nsOf := func(ns uint64, a netip.Addr) (uint64, bool) {
		if a.IsLoopback() {
			return ns, true
		}
		m, ok := addrNS[a]
		return m, ok
	}
	udpAt := func(ns uint64, ap netip.AddrPort) (sock, bool) {
		target, ok := nsOf(ns, ap.Addr())
		if !ok || target != ns {
			return sock{}, false
		}
		for _, u := range udpSocks[ns] {
			if u.port == ap.Port() && (u.addr == ap.Addr() || u.addr.IsUnspecified()) {
				return u, true
			}
		}
		return sock{}, false
	}
	classify := func(ip netip.Addr, outbound bool) string {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip) {
			return ip.String()
		}
		if outbound && r.opt.PublicPeers {
			return ip.String()
		}
		return contract.PeerPublic
	}
	// outboundPeer names the destination of an outbound connection and its
	// listening port: a published port resolves to its container's port.
	outboundPeer := func(proto string, ns uint64, dst netip.AddrPort) (peer, peerHost string, port uint16) {
		target, local := nsOf(ns, dst.Addr())
		if local && target == hostNS {
			if m, ok := ports.Lookup(mappings, proto, dst.Addr(), dst.Port()); ok {
				return m.Workload, r.opt.Host, m.ContainerPort
			}
		}
		if local {
			if l, ok := listening(proto, target, dst); ok {
				return l.workload, r.opt.Host, dst.Port()
			}
		}
		return classify(dst.Addr(), true), "", dst.Port()
	}
	allowed := func(k connKey, addrs ...netip.Addr) bool {
		for _, a := range addrs {
			if !addrOK(a) {
				return false
			}
		}
		return !f.Ports.Excludes(k.port) && f.Workload(k.workload) && (k.peerHost == "" || f.Workload(k.peer))
	}

	// Pass 2: classify and aggregate.
	deltas := map[connKey][2]uint64{}
	conns := map[connKey]int{}
	curListeners := map[listenerKey]bool{}
	curUnixListeners := map[unixListenerKey]bool{}
	workloads := map[string]workload.Workload{}
	last := map[sockKey][2]uint64{}
	inboundUDP := map[sock]bool{}
	add := func(k connKey, pid int, sent, recv uint64, open bool) {
		d := deltas[k]
		deltas[k] = [2]uint64{d[0] + sent, d[1] + recv}
		if open {
			conns[k]++
		}
		keepOldest(workloads, named[pid])
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ns := range s.Namespaces {
		for _, so := range ns.Sockets {
			pid, w, ok := owner(so.Inode)
			if !ok {
				continue
			}
			if so.State == collect.StateListen {
				if mapped(contract.ProtoTCP, ns.Inode, so.Local) {
					continue
				}
				port := servicePort(so.Local)
				if f.Ports.Excludes(port) || !addrOK(so.Local.Addr()) || !f.Workload(w.Key) {
					filtered[collect.TCP]++
					continue
				}
				curListeners[listenerKey{w.Key, contract.ProtoTCP, so.Local.Addr(), port, ns.Host}] = true
				keepOldest(workloads, w)
				continue
			}

			k := connKey{workload: w.Key, proto: contract.ProtoTCP}
			if _, in := listening(contract.ProtoTCP, ns.Inode, so.Local); in {
				if proxies[pid] && mapped(contract.ProtoTCP, ns.Inode, so.Local) {
					continue
				}
				k.direction, k.port = contract.DirectionInbound, servicePort(so.Local)
				if peer, ok := endpoints[endpointKey(ns.Inode, so.Remote)]; ok {
					if proxies[peer] {
						continue // the client that dialed the published port reports it
					}
					k.peer, k.peerHost = named[peer].Key, r.opt.Host
				} else {
					k.peer = classify(so.Remote.Addr(), false)
				}
			} else {
				k.direction = contract.DirectionOutbound
				k.peer, k.peerHost, k.port = outboundPeer(contract.ProtoTCP, ns.Inode, so.Remote)
				if proxies[pid] && published[k.peer] {
					continue
				}
			}
			if !allowed(k, so.Local.Addr(), so.Remote.Addr()) {
				filtered[collect.TCP]++
				continue
			}
			sk := sockKey{ns: ns.Inode, cookie: so.Cookie}
			prev := r.last[sk]
			cur := [2]uint64{so.BytesSent, so.BytesReceived}
			last[sk] = cur
			add(k, pid, sub(cur[0], prev[0]), sub(cur[1], prev[1]), so.State == collect.StateEstablished)
		}

		for _, fl := range ns.Flows {
			sk := sockKey{ns: ns.Inode, src: fl.OrigSrc, dst: fl.OrigDst}
			prev := r.last[sk]
			cur := [2]uint64{fl.BytesOrig, fl.BytesReply}
			last[sk] = cur
			dOrig, dReply := sub(cur[0], prev[0]), sub(cur[1], prev[1])

			if l, ok := udpAt(ns.Inode, fl.ReplySrc); ok && !(proxies[l.pid] && mapped(contract.ProtoUDP, ns.Inode, fl.ReplySrc)) {
				k := connKey{workload: l.workload, proto: contract.ProtoUDP, direction: contract.DirectionInbound, port: servicePort(fl.ReplySrc)}
				client, local := nsOf(ns.Inode, fl.OrigSrc.Addr())
				c, found := sock{}, false
				if local {
					c, found = udpAt(client, fl.OrigSrc)
				}
				if found {
					k.peer, k.peerHost = c.workload, r.opt.Host
				} else {
					k.peer = classify(fl.OrigSrc.Addr(), false)
				}
				switch {
				case found && proxies[c.pid]:
				case !allowed(k, fl.OrigSrc.Addr(), fl.ReplySrc.Addr()):
					filtered[collect.UDP]++
				default:
					inboundUDP[l] = true
					add(k, l.pid, dReply, dOrig, true)
				}
			}
			if l, ok := udpAt(ns.Inode, fl.OrigSrc); ok {
				k := connKey{workload: l.workload, proto: contract.ProtoUDP, direction: contract.DirectionOutbound}
				k.peer, k.peerHost, k.port = outboundPeer(contract.ProtoUDP, ns.Inode, fl.OrigDst)
				switch {
				case proxies[l.pid] && published[k.peer]:
				case !allowed(k, fl.OrigSrc.Addr(), fl.OrigDst.Addr()):
					filtered[collect.UDP]++
				default:
					add(k, l.pid, dOrig, dReply, true)
				}
			}
		}
	}

	// UDP has no listen state: an unconnected socket is a listener when its
	// port is below the ephemeral range or a flow arrived on it.
	for _, ns := range s.Namespaces {
		for _, u := range udpSocks[ns.Inode] {
			if u.connected || (u.port >= ephemeralLow && !inboundUDP[u]) {
				continue
			}
			ap := netip.AddrPortFrom(u.addr, u.port)
			if mapped(contract.ProtoUDP, ns.Inode, ap) {
				continue
			}
			port := servicePort(ap)
			if f.Ports.Excludes(port) || !addrOK(u.addr) || !f.Workload(u.workload) {
				filtered[collect.UDP]++
				continue
			}
			curListeners[listenerKey{u.workload, contract.ProtoUDP, u.addr, port, ns.Host}] = true
			keepOldest(workloads, named[u.pid])
		}
	}

	// Unix sockets: the dialing end of a connection to a named socket
	// reports it, naming the listening end's workload as the peer.
	for _, u := range unixByInode {
		pid, w, ok := owner(u.Inode)
		if !ok {
			continue
		}
		name := stablePath(u.Name)
		if u.Peer == 0 {
			if name == "" || u.State == collect.StateEstablished {
				continue
			}
			if !f.Workload(w.Key) {
				filtered[collect.Unix]++
				continue
			}
			curUnixListeners[unixListenerKey{w.Key, name}] = true
			keepOldest(workloads, w)
			continue
		}
		p, ok := unixByInode[u.Peer]
		path := stablePath(p.Name)
		if !ok || name != "" || path == "" {
			continue
		}
		_, pw, ok := owner(p.Inode)
		if !ok {
			continue
		}
		if !f.Workload(w.Key) || !f.Workload(pw.Key) {
			filtered[collect.Unix]++
			continue
		}
		add(connKey{workload: w.Key, proto: collect.Unix, peer: pw.Key, path: path}, pid, 0, 0, true)
	}

	var curMappings []ports.Mapping
	for _, m := range mappings {
		if !f.Workload(m.Workload) || !addrOK(m.HostAddr) {
			filtered[m.Proto]++
			continue
		}
		curMappings = append(curMappings, m)
	}

	now := r.now()
	for k, d := range deltas {
		b := r.bytes[k]
		if b == nil {
			b = &[2]uint64{}
			r.bytes[k] = b
		}
		b[0] += d[0]
		b[1] += d[1]
	}
	for k := range r.conns {
		r.conns[k] = 0
	}
	for k := range deltas {
		r.conns[k] = conns[k]
	}
	for k, n := range r.conns {
		d := deltas[k]
		if n > 0 || d[0]+d[1] > 0 {
			r.active[k] = now
		}
		if now.Sub(r.active[k]) > staleAfter {
			delete(r.conns, k)
			delete(r.bytes, k)
			delete(r.active, k)
			delete(r.score, k)
			delete(r.kept, k)
			delete(r.dropped, k)
			continue
		}
		r.score[k] = (1-scoreWeight)*r.score[k] + scoreWeight*float64(d[0]+d[1]+uint64(n))
	}
	for k, w := range workloads {
		r.workloadSeen[k] = now
		if old, ok := r.workloads[k]; !ok || w.Started.Before(old.Started) || old.Started.IsZero() {
			r.workloads[k] = w
		}
	}
	for k, seen := range r.workloadSeen {
		if now.Sub(seen) > staleAfter {
			delete(r.workloads, k)
			delete(r.workloadSeen, k)
		}
	}
	r.addrs, r.listeners, r.unixListeners, r.mappings, r.last = hostAddrs, curListeners, curUnixListeners, curMappings, last
	for c, n := range filtered {
		r.filtered[c] += uint64(n)
	}
	r.errors["workloads"] += uint64(resolveErrs)
	r.applyCaps()
}

// applyCaps picks the published connection keys: at most MaxPeers per
// workload, then as many as fit in MaxSeries beside the other series,
// highest traffic first. A kept key's score counts hysteresis times, so a
// dropped one returns only by beating it by that much.
func (r *Registry) applyCaps() {
	maxPeers, budget := r.opt.MaxPeers, r.opt.MaxSeries-r.fixedSeries()
	if maxPeers <= 0 {
		maxPeers = math.MaxInt
	}
	if r.opt.MaxSeries <= 0 {
		budget = math.MaxInt
	}
	type candidate struct {
		k    connKey
		rank float64
	}
	order := func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.rank, a.rank), compareBool(r.kept[b.k], r.kept[a.k]), compareKeys(a.k, b.k))
	}
	perWorkload := map[string][]candidate{}
	for k := range r.conns {
		rank := r.score[k]
		if r.kept[k] {
			rank *= hysteresis
		}
		perWorkload[k.workload] = append(perWorkload[k.workload], candidate{k, rank})
	}
	var survivors []candidate
	for _, cs := range perWorkload {
		slices.SortFunc(cs, order)
		survivors = append(survivors, cs[:min(len(cs), maxPeers)]...)
	}
	slices.SortFunc(survivors, order)
	kept := map[connKey]bool{}
	for _, c := range survivors {
		if n := r.seriesOf(c.k); n <= budget {
			budget -= n
			kept[c.k] = true
		}
	}
	for k := range r.conns {
		if kept[k] {
			delete(r.dropped, k)
		} else if !r.dropped[k] {
			r.dropped[k] = true
			r.truncated[k.proto]++
		}
	}
	r.kept = kept
}

var (
	healthCollectors    = []string{collect.TCP, collect.UDP, collect.Unix, collect.Conntrack, "workloads"}
	filteredCollectors  = []string{collect.TCP, collect.UDP, collect.Unix, collectorAddresses}
	truncatedCollectors = []string{collect.TCP, collect.UDP, collect.Unix}
)

// fixedSeries counts the series WriteTo writes besides connections.
func (r *Registry) fixedSeries() int {
	return 2 + len(healthCollectors) + len(filteredCollectors) + len(truncatedCollectors) +
		len(r.addrs) + len(r.workloads) + len(r.listeners) + len(r.unixListeners) + len(r.mappings)
}

// seriesOf counts the series a connection key writes: Unix sockets and UDP
// without conntrack accounting have no byte counters.
func (r *Registry) seriesOf(k connKey) int {
	if b := r.bytes[k]; k.proto == contract.ProtoTCP || (k.proto == contract.ProtoUDP && b != nil && b[0]+b[1] > 0) {
		return 3
	}
	return 1
}

// WriteTo renders the metrics in the Prometheus text format.
func (r *Registry) WriteTo(out io.Writer) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := contract.NewWriter()
	base := func(kv ...string) contract.Labels {
		l := contract.Labels{contract.LabelHost: r.opt.Host, contract.LabelNetwork: r.opt.Network}
		for i := 0; i+1 < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return l
	}

	w.Add(contract.ExporterInfo, contract.Gauge, base(
		contract.LabelContract, contract.Version, contract.LabelVersion, r.opt.Version,
		contract.LabelMode, contract.ModeStandard), 1)
	for _, c := range healthCollectors {
		w.Add(contract.ExporterCollectErrors, contract.Counter, base(contract.LabelCollector, c), float64(r.errors[c]))
	}
	for _, c := range filteredCollectors {
		w.Add(contract.ExporterFiltered, contract.Counter, base(contract.LabelCollector, c), float64(r.filtered[c]))
	}
	for _, c := range truncatedCollectors {
		w.Add(contract.ExporterTruncated, contract.Counter, base(contract.LabelCollector, c), float64(r.truncated[c]))
	}

	for _, a := range r.addrs {
		w.Add(contract.HostAddress, contract.Gauge, base(
			contract.LabelInterface, a.Interface, contract.LabelAddress, a.IP.String(),
			contract.LabelScope, scope(a)), 1)
	}
	for _, wl := range r.workloads {
		w.Add(contract.WorkloadInfo, contract.Gauge, base(
			contract.LabelWorkload, wl.Key, contract.LabelKind, wl.Kind, contract.LabelGroup, wl.Group,
			contract.LabelRole, wl.Role, contract.LabelName, wl.Name, contract.LabelImage, wl.Image), 1)
	}
	for l := range r.listeners {
		netns := contract.NetnsPrivate
		if l.host {
			netns = contract.NetnsHost
		}
		w.Add(contract.Listener, contract.Gauge, base(
			contract.LabelWorkload, l.workload, contract.LabelProto, l.proto,
			contract.LabelAddress, l.addr.String(), contract.LabelPort, strconv.Itoa(int(l.port)),
			contract.LabelNetns, netns), 1)
	}
	for _, m := range r.mappings {
		w.Add(contract.PortMapping, contract.Gauge, base(
			contract.LabelProto, m.Proto, contract.LabelHostAddress, m.HostAddr.String(),
			contract.LabelHostPort, strconv.Itoa(int(m.HostPort)), contract.LabelWorkload, m.Workload,
			contract.LabelContainerPort, strconv.Itoa(int(m.ContainerPort))), 1)
	}
	for l := range r.unixListeners {
		w.Add(contract.UnixListener, contract.Gauge, base(contract.LabelWorkload, l.workload, contract.LabelPath, l.path), 1)
	}
	for k := range r.kept {
		if k.proto == collect.Unix {
			w.Add(contract.UnixConnections, contract.Gauge, base(
				contract.LabelWorkload, k.workload, contract.LabelPeer, k.peer, contract.LabelPath, k.path), float64(r.conns[k]))
			continue
		}
		conn := func(kv ...string) contract.Labels {
			return base(append([]string{
				contract.LabelWorkload, k.workload, contract.LabelProto, k.proto,
				contract.LabelDirection, k.direction, contract.LabelPeer, k.peer,
				contract.LabelPeerHost, k.peerHost, contract.LabelPort, strconv.Itoa(int(k.port)),
			}, kv...)...)
		}
		w.Add(contract.Connections, contract.Gauge, conn(), float64(r.conns[k]))
		if r.seriesOf(k) == 3 {
			b := r.bytes[k]
			w.Add(contract.ConnectionBytes, contract.Counter, conn(contract.LabelFlow, contract.FlowSent), float64(b[0]))
			w.Add(contract.ConnectionBytes, contract.Counter, conn(contract.LabelFlow, contract.FlowReceived), float64(b[1]))
		}
	}
	w.Add(contract.ExporterSeries, contract.Gauge, base(), float64(w.Len()+1))
	return w.WriteTo(out)
}

// scope is host for addresses other hosts cannot reach: loopback and
// container bridges.
func scope(a collect.Addr) string {
	if a.IP.IsLoopback() || a.Interface == "lo" ||
		strings.HasPrefix(a.Interface, "docker") || strings.HasPrefix(a.Interface, "br-") ||
		strings.HasPrefix(a.Interface, "veth") {
		return contract.ScopeHost
	}
	return contract.ScopeNetwork
}

// dockerDNS is Docker's embedded resolver in every container namespace. It
// listens on random ports that the container's NAT rules redirect port 53
// to, so its sockets count as port 53.
var dockerDNS = netip.MustParseAddr("127.0.0.11")

// servicePort is the port clients use to reach a local endpoint.
func servicePort(local netip.AddrPort) uint16 {
	if local.Addr() == dockerDNS {
		return 53
	}
	return local.Port()
}

// ephemeralLow is the start of Linux's default ephemeral port range.
const ephemeralLow = 32768

var cgnat = netip.MustParsePrefix("100.64.0.0/10") // Tailscale, NetBird, carrier NAT

var (
	hexRun   = regexp.MustCompile(`[0-9a-f]{12,}`) // container IDs, hashes
	digitRun = regexp.MustCompile(`[0-9]{3,}`)     // PIDs, random suffixes
	autobind = regexp.MustCompile(`^@[0-9a-f]{5}$`)
)

// stablePath returns a Unix socket name fit for a label, or "" for names
// that change per instance: IDs in paths, and abstract names that are
// autobound or carry numbers.
func stablePath(name string) string {
	if name == "" || hexRun.MatchString(name) || strings.ContainsFunc(name, func(c rune) bool { return !unicode.IsPrint(c) }) {
		return ""
	}
	if name[0] == '@' && (autobind.MatchString(name) || digitRun.MatchString(name)) {
		return ""
	}
	return name
}

func keepOldest(m map[string]workload.Workload, w workload.Workload) {
	if old, ok := m[w.Key]; !ok || (!w.Started.IsZero() && w.Started.Before(old.Started)) {
		m[w.Key] = w
	}
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func compareKeys(a, b connKey) int {
	return cmp.Or(strings.Compare(a.workload, b.workload), strings.Compare(a.proto, b.proto),
		strings.Compare(a.direction, b.direction), strings.Compare(a.peer, b.peer),
		strings.Compare(a.path, b.path), cmp.Compare(a.port, b.port))
}

// sub returns a-b, or a when the counter went backwards.
func sub(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return a - b
}
