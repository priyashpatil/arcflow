// Package registry turns collector samples into contract v1alpha1 metrics:
// it names each socket's workload, classifies its direction and peer,
// aggregates per workload, peer, and port, accumulates byte counters that
// never reset while the exporter runs, and bounds cardinality.
package registry

import (
	"cmp"
	"io"
	"maps"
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
	"github.com/priyashpatil/arcflow/internal/exporter/dns"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
	"github.com/priyashpatil/arcflow/internal/exporter/ports"
	"github.com/priyashpatil/arcflow/internal/exporter/workload"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Options are the publishing choices from the exporter's flags.
type Options struct {
	Host, Network, Version string
	PublicPeers            bool // keep outbound public addresses
	PublicPrefixes         bool // keep outbound public addresses as their /24 or /48
	Filter                 filter.Set
	MaxSeries, MaxPeers    int           // per host and per workload; zero is unlimited
	EphemeralLow           uint16        // start of the ephemeral port range; zero is Linux's default
	Names                  Namer         // names public peers by the domain they were dialed by; nil for none
	Folds                  []filter.Fold // inbound clients published as a named group; the first match wins
}

// Namer returns the name a public address was last resolved from.
type Namer interface {
	Lookup(netip.Addr) (string, bool)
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
	// A socket or flow missing from this many samples in a row is
	// forgotten; until then a read that missed it does not restart its
	// counts.
	missedSamples = 3
	// Most domains on public peers, and most names published with them;
	// past these, new ones go unnamed until old ones are unused for
	// staleAfter.
	maxDomains = 64
	maxNames   = 100
)

const (
	collectorAddresses = "addresses" // filtered host addresses
	collectorWorkloads = "workloads"
)

// connKey is one aggregated connection series; proto is collect.Unix for
// Unix sockets, which use path and leave direction and port empty. domain is
// the registered domain an outbound public peer was dialed by.
type connKey struct {
	workload, proto, direction, peer, peerHost, path, domain string
	port                                                     uint16
}

// peerName is a full name an outbound public peer was dialed by.
type peerName struct{ peer, domain, name string }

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
	proto      string
	src, dst   netip.AddrPort
}

// sockState is an open socket or flow. A TCP socket is classified once and
// keeps its key while it lives, so it does not change series when the other
// end or its listener goes first.
type sockState struct {
	bytes  [2]uint64 // counts already added
	key    connKey
	missed int // samples since it was last seen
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
	workloadGone  map[string]int // samples since last seen
	listeners     map[listenerKey]bool
	unixListeners map[unixListenerKey]bool
	mappings      []ports.Mapping
	conns         map[connKey]int        // open connections or flows at the last sample
	bytes         map[connKey]*[2]uint64 // sent, received; never reset
	active        map[connKey]time.Time  // last open connection or byte change
	score         map[connKey]float64    // recent traffic, ranks peers for the caps
	kept          map[connKey]bool       // published under the caps
	dropped       map[any]bool           // any series key truncated by the caps
	socks         map[sockKey]*sockState // per open socket or flow
	localAddrs    map[netip.Addr]int     // namespace addresses, samples since last seen
	errors        map[string]uint64      // per collector
	filtered      map[string]uint64      // per collector
	truncated     map[string]uint64      // per collector
	sampled       time.Time              // end of the last Update
	domains       map[string]time.Time   // domains on peers, last used
	names         map[peerName]time.Time // names behind them, last used
	triggers      []workload.Trigger     // published timers
	running       []string               // workloads with a process, sockets or not
	hidden        map[string]bool        // workloads the netns filter dropped at the last sample
}

// New returns an empty registry.
func New(opt Options) *Registry {
	return &Registry{
		opt:           opt,
		now:           time.Now,
		workloads:     map[string]workload.Workload{},
		workloadSeen:  map[string]time.Time{},
		workloadGone:  map[string]int{},
		listeners:     map[listenerKey]bool{},
		unixListeners: map[unixListenerKey]bool{},
		conns:         map[connKey]int{},
		bytes:         map[connKey]*[2]uint64{},
		active:        map[connKey]time.Time{},
		score:         map[connKey]float64{},
		kept:          map[connKey]bool{},
		dropped:       map[any]bool{},
		socks:         map[sockKey]*sockState{},
		localAddrs:    map[netip.Addr]int{},
		errors:        map[string]uint64{},
		filtered:      map[string]uint64{},
		truncated:     map[string]uint64{},
		domains:       map[string]time.Time{},
		names:         map[peerName]time.Time{},
	}
}

// domainOf returns the domain a public peer address was dialed by, under
// the caps, and remembers the full name for publishing.
func (r *Registry) domainOf(peer string, ip netip.Addr, now time.Time) string {
	if r.opt.Names == nil || !dns.Public(ip) {
		return ""
	}
	name, ok := r.opt.Names.Lookup(ip)
	d := dns.Domain(name)
	if !ok || d == "" {
		return ""
	}
	if _, seen := r.domains[d]; !seen && len(r.domains) >= maxDomains {
		return ""
	}
	r.domains[d] = now
	if n := (peerName{peer, d, name}); r.names[n] != (time.Time{}) || len(r.names) < maxNames {
		r.names[n] = now
	}
	return d
}

// SetTriggers replaces the timers that start workloads, keeping those
// the workload filters publish.
func (r *Registry) SetTriggers(ts []workload.Trigger) {
	ts = slices.DeleteFunc(slices.Clone(ts), func(t workload.Trigger) bool { return !r.opt.Filter.Workload(t.Workload) })
	r.mu.Lock()
	r.triggers = ts
	r.mu.Unlock()
}

// SetRunning replaces the workloads that have a process, keeping those the
// workload filters publish.
func (r *Registry) SetRunning(keys []string) {
	keys = slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !r.opt.Filter.Workload(k) })
	r.mu.Lock()
	r.running = keys
	r.mu.Unlock()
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
// before the lock is taken, since it may call the container runtime. The
// sockets of a PID it fails for are skipped this sample.
func (r *Registry) Update(s collect.Snapshot, resolve func(pid int) (workload.Workload, error)) {
	f := r.opt.Filter
	named := map[int]workload.Workload{}
	failed := map[int]bool{}
	resolveErrs := 0
	owner := func(inode uint32) (int, workload.Workload, bool) {
		pid, ok := s.Owners[inode]
		if !ok || inode == 0 || failed[pid] {
			return 0, workload.Workload{}, false
		}
		w, ok := named[pid]
		if !ok {
			var err error
			if w, err = resolve(pid); err != nil {
				resolveErrs++
				failed[pid] = true
				return 0, workload.Workload{}, false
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
	nsWorkloads := map[uint64]map[string]bool{}
	var hostNS uint64
	nsAddrs := map[uint64][]collect.Addr{}
	ownsNS := func(ns uint64, local netip.AddrPort, w workload.Workload) {
		if local.Addr() == dockerDNS {
			return
		}
		if nsWorkloads[ns] == nil {
			nsWorkloads[ns] = map[string]bool{}
		}
		nsWorkloads[ns][w.Key] = true
	}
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
		nsAddrs[ns.Inode] = ns.Addrs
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
			ownsNS(ns.Inode, so.Local, w)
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
			ownsNS(ns.Inode, so.Local, w)
			u := sock{contract.ProtoUDP, so.Local.Addr(), so.Local.Port(), w.Key, pid, so.State == collect.StateEstablished}
			udpSocks[ns.Inode] = append(udpSocks[ns.Inode], u)
			if !u.connected {
				listeners[ns.Inode] = append(listeners[ns.Inode], u)
			}
		}
		for _, u := range ns.Unix {
			unixByInode[u.Inode] = u
			owner(u.Inode)
		}
	}
	// nsOwner is the one workload with sockets in a namespace, if only one.
	nsOwner := map[uint64]string{}
	// excluded are the private namespaces the netns filter drops, and hidden
	// their workloads, dropped everywhere, as peers too.
	excluded, hidden := map[uint64]bool{}, map[string]bool{}
	for ns, ws := range nsWorkloads {
		if len(ws) == 1 && ns != hostNS {
			for w := range ws {
				nsOwner[ns] = w
			}
		}
		if ns != hostNS && !f.Netns(ws) {
			excluded[ns] = true
			maps.Copy(hidden, ws)
		}
	}
	publish := func(key string) bool { return f.Workload(key) && !hidden[key] }
	hiddenConn := func(k connKey) bool { return hidden[k.workload] || hidden[k.peer] }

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
	// peerAddr is a peer address as a label. An address on this host, now
	// or in recent samples, that no workload explains would be a container
	// address, so it is refused, as are multicast and broadcast.
	peerAddr := func(ns uint64, ip netip.Addr, outbound bool) (string, bool) {
		_, recent := r.localAddrs[ip]
		if _, local := nsOf(ns, ip); local || recent || ip.IsMulticast() || ip == broadcast {
			return "", false
		}
		if ip.IsPrivate() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip) || (outbound && r.opt.PublicPeers && !r.opt.PublicPrefixes) {
			return ip.String(), true
		}
		if outbound && r.opt.PublicPrefixes {
			ip = ip.Unmap()
			bits := 24
			if ip.Is6() {
				bits = 48
			}
			return netip.PrefixFrom(ip, bits).Masked().String(), true
		}
		return contract.PeerPublic, true
	}
	// fold names the client group a client at src reaching port folds
	// into, when a fold rule matches it.
	on := func(ns uint64) func(string, netip.Addr) bool {
		return func(iface string, a netip.Addr) bool {
			return slices.ContainsFunc(nsAddrs[ns], func(x collect.Addr) bool { return x.Interface == iface && x.Prefix.Contains(a) })
		}
	}
	fold := func(ns uint64, src netip.Addr, port uint16) (string, bool) {
		for _, fo := range r.opt.Folds {
			if fo.Match(src.Unmap(), port, on(ns)) {
				return contract.PeerClients + fo.Name, true
			}
		}
		return "", false
	}
	// isClient says an address is one a fold rule's sources hold, whatever
	// the port: a client's own.
	isClient := func(ns uint64, a netip.Addr) bool {
		for _, fo := range r.opt.Folds {
			if fo.Ports = nil; fo.Match(a.Unmap(), 0, on(ns)) {
				return true
			}
		}
		return false
	}
	// clientPeer names an inbound connection's client that no local socket
	// matches: the workload owning its namespace, else its client group,
	// else its address. A client folded into a group publishes no address,
	// so the address filters do not apply to it.
	clientPeer := func(ns uint64, src netip.Addr, port uint16) (peer, peerHost string, folded, ok bool) {
		target, local := nsOf(ns, src)
		if local && nsOwner[target] != "" {
			return nsOwner[target], r.opt.Host, false, true
		}
		if name, ok := fold(ns, src, port); ok && !local {
			return name, "", true, true
		}
		peer, ok = peerAddr(ns, src, false)
		return peer, "", false, ok
	}
	// outboundPeer names the destination of an outbound connection and its
	// listening port: a published port resolves to its container's port.
	outboundPeer := func(proto string, ns uint64, dst netip.AddrPort) (peer, peerHost string, port uint16, ok bool) {
		target, local := nsOf(ns, dst.Addr())
		if local && target == hostNS {
			if m, ok := ports.Lookup(mappings, proto, dst.Addr(), dst.Port()); ok {
				return m.Workload, r.opt.Host, m.ContainerPort, true
			}
		}
		if local {
			if l, ok := listening(proto, target, dst); ok {
				return l.workload, r.opt.Host, dst.Port(), true
			}
			if w := nsOwner[target]; w != "" {
				return w, r.opt.Host, dst.Port(), true
			}
		}
		peer, ok = peerAddr(ns, dst.Addr(), true)
		return peer, "", dst.Port(), ok
	}
	allowed := func(k connKey, addrs ...netip.Addr) bool {
		for _, a := range addrs {
			if !addrOK(a) {
				return false
			}
		}
		return !f.Ports.Excludes(k.port) && publish(k.workload) && (k.peerHost == "" || publish(k.peer))
	}
	// tcpKey classifies a TCP connection; false skips it this sample.
	tcpKey := func(ns uint64, so collect.Socket, pid int, w workload.Workload) (connKey, bool) {
		k, ok := connKey{workload: w.Key, proto: contract.ProtoTCP}, true
		addrs := []netip.Addr{so.Local.Addr(), so.Remote.Addr()}
		if _, in := listening(contract.ProtoTCP, ns, so.Local); in {
			if proxies[pid] && mapped(contract.ProtoTCP, ns, so.Local) {
				return k, false
			}
			k.direction, k.port = contract.DirectionInbound, servicePort(so.Local)
			if peer, found := endpoints[endpointKey(ns, so.Remote)]; found {
				if proxies[peer] {
					return k, false // the client that dialed the published port reports it
				}
				k.peer, k.peerHost = named[peer].Key, r.opt.Host
			} else {
				var folded bool
				k.peer, k.peerHost, folded, ok = clientPeer(ns, so.Remote.Addr(), k.port)
				if folded {
					addrs = addrs[:1]
				}
			}
		} else {
			k.direction = contract.DirectionOutbound
			k.peer, k.peerHost, k.port, ok = outboundPeer(contract.ProtoTCP, ns, so.Remote)
			if ok && k.peerHost == "" {
				k.domain = r.domainOf(k.peer, so.Remote.Addr(), r.now())
			}
			if proxies[pid] && published[k.peer] {
				return k, false
			}
		}
		if ok && !allowed(k, addrs...) {
			filtered[collect.TCP]++
			return k, false
		}
		return k, ok
	}

	// Pass 2: classify and aggregate.
	deltas := map[connKey][2]uint64{}
	conns := map[connKey]int{}
	curListeners := map[listenerKey]bool{}
	curUnixListeners := map[unixListenerKey]bool{}
	workloads := map[string]workload.Workload{}
	inboundUDP := map[sock]bool{}
	add := func(k connKey, pid int, sent, recv uint64, open bool) {
		d := deltas[k]
		deltas[k] = [2]uint64{d[0] + sent, d[1] + recv}
		if open {
			conns[k]++
		}
		if w, ok := named[pid]; ok {
			keepOldest(workloads, w)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, st := range r.socks {
		st.missed++
	}
	for _, ns := range s.Namespaces {
		for _, so := range ns.Sockets {
			sk := sockKey{ns: ns.Inode, cookie: so.Cookie}
			st := r.socks[sk]
			if st != nil {
				st.missed = 0
			}
			pid, w, ok := owner(so.Inode)
			if !ok {
				continue
			}
			// A socket classified before its namespace or peer was excluded
			// is classified again once neither is.
			if excluded[ns.Inode] || st != nil && hiddenConn(st.key) {
				delete(r.socks, sk)
				filtered[collect.TCP]++
				continue
			}
			if so.State == collect.StateListen {
				if mapped(contract.ProtoTCP, ns.Inode, so.Local) {
					continue
				}
				port := servicePort(so.Local)
				if f.Ports.Excludes(port) || !addrOK(so.Local.Addr()) || !publish(w.Key) {
					filtered[collect.TCP]++
					continue
				}
				curListeners[listenerKey{w.Key, contract.ProtoTCP, so.Local.Addr(), port, ns.Host}] = true
				keepOldest(workloads, w)
				continue
			}

			if st == nil {
				k, ok := tcpKey(ns.Inode, so, pid, w)
				if !ok {
					continue
				}
				st = &sockState{key: k}
				r.socks[sk] = st
			}
			cur := [2]uint64{so.BytesSent, so.BytesReceived}
			add(st.key, pid, sub(cur[0], st.bytes[0]), sub(cur[1], st.bytes[1]), so.State == collect.StateEstablished)
			st.bytes = cur
		}

		for _, fl := range ns.Flows {
			proto := contract.ProtoUDP
			if fl.Proto == collect.TCP {
				proto = contract.ProtoTCP
			}
			sk := sockKey{ns: ns.Inode, proto: proto, src: fl.OrigSrc, dst: fl.OrigDst}
			st := r.socks[sk]
			if st == nil {
				st = &sockState{}
				r.socks[sk] = st
			}
			dOrig, dReply := sub(fl.BytesOrig, st.bytes[0]), sub(fl.BytesReply, st.bytes[1])
			st.bytes, st.missed = [2]uint64{fl.BytesOrig, fl.BytesReply}, 0
			if excluded[ns.Inode] {
				filtered[proto]++
				continue
			}

			// A flow neither from nor to this namespace is one it forwards,
			// such as a router's or a VPN gateway's. It is published only
			// from a folded client to an address that is neither public nor
			// another client's, so traffic routed out to the internet, or
			// between clients, stays hidden.
			_, fromHere := nsOf(ns.Inode, fl.OrigSrc.Addr())
			_, toHere := nsOf(ns.Inode, fl.ReplySrc.Addr())
			if !fromHere && !toHere {
				name, folded := fold(ns.Inode, fl.OrigSrc.Addr(), fl.ReplySrc.Port())
				dst, known := peerAddr(ns.Inode, fl.ReplySrc.Addr(), false)
				k := connKey{workload: name, proto: proto, direction: contract.DirectionForwarded, peer: dst, port: fl.ReplySrc.Port()}
				switch {
				case !folded, !known, dst == contract.PeerPublic:
				case isClient(ns.Inode, fl.ReplySrc.Addr()), !addrOK(fl.ReplySrc.Addr()), f.Ports.Excludes(k.port):
					filtered[proto]++
				default:
					add(k, 0, dOrig, dReply, true)
				}
				continue
			}
			if proto != contract.ProtoUDP {
				continue
			}

			if l, ok := udpAt(ns.Inode, fl.ReplySrc); ok && !(proxies[l.pid] && mapped(contract.ProtoUDP, ns.Inode, fl.ReplySrc)) {
				k := connKey{workload: l.workload, proto: contract.ProtoUDP, direction: contract.DirectionInbound, port: servicePort(fl.ReplySrc)}
				client, local := nsOf(ns.Inode, fl.OrigSrc.Addr())
				c, found, known, folded := sock{}, false, true, false
				if local {
					c, found = udpAt(client, fl.OrigSrc)
				}
				if found {
					k.peer, k.peerHost = c.workload, r.opt.Host
				} else {
					k.peer, k.peerHost, folded, known = clientPeer(ns.Inode, fl.OrigSrc.Addr(), k.port)
				}
				addrs := []netip.Addr{fl.ReplySrc.Addr(), fl.OrigSrc.Addr()}
				if folded {
					addrs = addrs[:1]
				}
				switch {
				case found && proxies[c.pid], !known:
				case !allowed(k, addrs...):
					filtered[collect.UDP]++
				default:
					inboundUDP[l] = true
					add(k, l.pid, dReply, dOrig, true)
				}
			}
			if l, ok := udpAt(ns.Inode, fl.OrigSrc); ok {
				k := connKey{workload: l.workload, proto: contract.ProtoUDP, direction: contract.DirectionOutbound}
				var known bool
				k.peer, k.peerHost, k.port, known = outboundPeer(contract.ProtoUDP, ns.Inode, fl.OrigDst)
				if known && k.peerHost == "" {
					k.domain = r.domainOf(k.peer, fl.OrigDst.Addr(), r.now())
				}
				switch {
				case !known, proxies[l.pid] && published[k.peer]:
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
	low := cmp.Or(r.opt.EphemeralLow, ephemeralLow)
	for _, ns := range s.Namespaces {
		for _, u := range udpSocks[ns.Inode] {
			if u.connected || (u.port >= low && !inboundUDP[u]) {
				continue
			}
			ap := netip.AddrPortFrom(u.addr, u.port)
			if mapped(contract.ProtoUDP, ns.Inode, ap) {
				continue
			}
			port := servicePort(ap)
			if excluded[ns.Inode] || f.Ports.Excludes(port) || !addrOK(u.addr) || !publish(u.workload) {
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
			if !publish(w.Key) {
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
		if !publish(w.Key) || !publish(pw.Key) {
			filtered[collect.Unix]++
			continue
		}
		add(connKey{workload: w.Key, proto: collect.Unix, peer: pw.Key, path: path}, pid, 0, 0, true)
	}

	var curMappings []ports.Mapping
	for _, m := range mappings {
		if !publish(m.Workload) || !addrOK(m.HostAddr) || f.Ports.Excludes(m.HostPort) || f.Ports.Excludes(m.ContainerPort) {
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
		if now.Sub(r.active[k]) > staleAfter || hiddenConn(k) {
			r.forget(k)
			continue
		}
		r.score[k] = (1-scoreWeight)*r.score[k] + scoreWeight*float64(d[0]+d[1]+uint64(n))
	}
	for k := range r.workloadGone {
		r.workloadGone[k]++
	}
	for k, w := range workloads {
		r.workloadSeen[k] = now
		r.workloadGone[k] = 0
		r.workloads[k] = w
	}
	maps.DeleteFunc(r.socks, func(_ sockKey, st *sockState) bool { return st.missed >= missedSamples })
	for k, n := range r.conns {
		if n > 0 && k.domain != "" {
			r.domains[k.domain] = now // a long-lived connection keeps its domain
		}
	}
	maps.DeleteFunc(r.domains, func(_ string, t time.Time) bool { return now.Sub(t) > staleAfter })
	maps.DeleteFunc(r.names, func(n peerName, t time.Time) bool {
		_, ok := r.domains[n.domain]
		return !ok || now.Sub(t) > staleAfter
	})
	for a := range r.localAddrs {
		r.localAddrs[a]++
	}
	for a := range addrNS {
		r.localAddrs[a] = 0
	}
	maps.DeleteFunc(r.localAddrs, func(_ netip.Addr, n int) bool { return n >= missedSamples })
	r.addrs, r.listeners, r.unixListeners, r.mappings = hostAddrs, curListeners, curUnixListeners, curMappings
	r.hidden = hidden
	// Over the series cap, absent workloads go after missedSamples, not
	// staleAfter, so the workloads present keep the room; connection keys
	// with nothing open that the caps did not publish go at once.
	over := r.opt.MaxSeries > 0 && r.series() > r.opt.MaxSeries
	for k, n := range r.conns {
		if over && n == 0 && !r.kept[k] {
			r.forget(k)
		}
	}
	for k, seen := range r.workloadSeen {
		if now.Sub(seen) > staleAfter || hidden[k] || over && r.workloadGone[k] >= missedSamples {
			delete(r.workloads, k)
			delete(r.workloadSeen, k)
			delete(r.workloadGone, k)
		}
	}
	for c, n := range filtered {
		r.filtered[c] += uint64(n)
	}
	r.errors[collectorWorkloads] += uint64(resolveErrs)
	r.applyCaps()
	r.sampled = r.now()
}

// forget drops a connection key's state.
func (r *Registry) forget(k connKey) {
	delete(r.conns, k)
	delete(r.bytes, k)
	delete(r.active, k)
	delete(r.score, k)
	delete(r.kept, k)
}

// applyCaps picks the published series under MaxSeries: workloads,
// listeners, port mappings, and Unix listeners in that order, those of
// process workloads last, up to half the budget; then connection keys, at
// most MaxPeers per workload, highest traffic first; then the rest of the
// others while room is left. A kept key's score counts hysteresis times, so
// a dropped one returns only by beating it by that much.
func (r *Registry) applyCaps() {
	maxPeers, budget := r.opt.MaxPeers, r.opt.MaxSeries-r.fixedSeries()
	if maxPeers <= 0 {
		maxPeers = math.MaxInt
	}
	reserve := budget / 2 // for connections
	if r.opt.MaxSeries <= 0 {
		budget, reserve = math.MaxInt, 0
	}
	fits := func(n int) bool {
		if n > budget {
			return false
		}
		budget -= n
		return true
	}
	dropped := map[any]bool{}
	drop := func(item any, collector string) {
		dropped[item] = true
		if !r.dropped[item] {
			r.truncated[collector]++
		}
	}
	// Anyone can name a process, so process workloads and their listeners
	// come after the others.
	type item struct {
		key       any
		collector string
	}
	var items, processes []item
	add := func(workload string, key any, collector string) {
		if r.workloads[workload].Kind == contract.KindProcess {
			processes = append(processes, item{key, collector})
		} else {
			items = append(items, item{key, collector})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(r.workloads)) {
		add(k, k, collectorWorkloads)
	}
	for _, l := range slices.SortedFunc(maps.Keys(r.listeners), compareListeners) {
		add(l.workload, l, l.proto)
	}
	for _, m := range r.mappings {
		add(m.Workload, m, m.Proto)
	}
	for _, l := range slices.SortedFunc(maps.Keys(r.unixListeners), func(a, b unixListenerKey) int {
		return cmp.Or(strings.Compare(a.workload, b.workload), strings.Compare(a.path, b.path))
	}) {
		add(l.workload, l, collect.Unix)
	}
	items = append(items, processes...)
	first := min(len(items), max(budget-reserve, 0))
	budget -= first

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
		if fits(r.seriesOf(c.k)) {
			kept[c.k] = true
		}
	}
	for k := range r.conns {
		if !kept[k] {
			drop(k, k.proto)
		}
	}
	for _, it := range items[first:] {
		if !fits(1) {
			drop(it.key, it.collector)
		}
	}
	r.kept, r.dropped = kept, dropped
}

// series counts the series WriteTo writes without the caps.
func (r *Registry) series() int {
	n := r.fixedSeries() + len(r.workloads) + len(r.listeners) + len(r.mappings) + len(r.unixListeners)
	for k := range r.conns {
		n += r.seriesOf(k)
	}
	return n
}

var (
	healthCollectors    = []string{collect.TCP, collect.UDP, collect.Unix, collect.Conntrack, collectorWorkloads}
	filteredCollectors  = []string{collect.TCP, collect.UDP, collect.Unix, collectorAddresses}
	truncatedCollectors = []string{collect.TCP, collect.UDP, collect.Unix, collectorWorkloads}
)

// fixedSeries counts the series WriteTo always writes.
func (r *Registry) fixedSeries() int {
	return 3 + len(healthCollectors) + len(filteredCollectors) + len(truncatedCollectors) + len(r.addrs) + len(r.names) + len(r.triggers) + len(r.running)
}

// seriesOf counts the series a connection key writes: Unix sockets and UDP
// without conntrack accounting have no byte counters.
func (r *Registry) seriesOf(k connKey) int {
	if b := r.bytes[k]; k.proto == contract.ProtoTCP || (k.proto == contract.ProtoUDP && b != nil && b[0]+b[1] > 0) {
		return 3
	}
	return 1
}

// WriteTo renders the metrics in the Prometheus text format, writing only
// after the lock is released so a slow reader cannot stall sampling.
func (r *Registry) WriteTo(out io.Writer) (int64, error) {
	return r.render().WriteTo(out)
}

func (r *Registry) render() *contract.Writer {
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
	var sampled float64
	if !r.sampled.IsZero() {
		sampled = float64(r.sampled.UnixMilli()) / 1000
	}
	w.Add(contract.ExporterLastSample, contract.Gauge, base(), sampled)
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
		var prefix string
		if a.Prefix.IsValid() {
			prefix = a.Prefix.String()
		}
		w.Add(contract.HostAddress, contract.Gauge, base(
			contract.LabelInterface, a.Interface, contract.LabelAddress, a.IP.String(),
			contract.LabelScope, scope(a), contract.LabelPrefix, prefix), 1)
	}
	for _, wl := range r.workloads {
		if r.dropped[wl.Key] {
			continue
		}
		w.Add(contract.WorkloadInfo, contract.Gauge, base(
			contract.LabelWorkload, wl.Key, contract.LabelKind, wl.Kind, contract.LabelGroup, wl.Group,
			contract.LabelRole, wl.Role, contract.LabelName, wl.Name, contract.LabelImage, wl.Image), 1)
	}
	for _, t := range r.triggers {
		w.Add(contract.WorkloadTrigger, contract.Gauge, base(
			contract.LabelWorkload, t.Workload, contract.LabelKind, contract.TriggerTimer, contract.LabelName, t.Timer), 1)
	}
	for _, k := range r.running {
		if !r.hidden[k] {
			w.Add(contract.WorkloadRunning, contract.Gauge, base(contract.LabelWorkload, k), 1)
		}
	}
	for l := range r.listeners {
		if r.dropped[l] {
			continue
		}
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
		if r.dropped[m] {
			continue
		}
		w.Add(contract.PortMapping, contract.Gauge, base(
			contract.LabelProto, m.Proto, contract.LabelHostAddress, m.HostAddr.String(),
			contract.LabelHostPort, strconv.Itoa(int(m.HostPort)), contract.LabelWorkload, m.Workload,
			contract.LabelContainerPort, strconv.Itoa(int(m.ContainerPort))), 1)
	}
	for l := range r.unixListeners {
		if r.dropped[l] {
			continue
		}
		w.Add(contract.UnixListener, contract.Gauge, base(contract.LabelWorkload, l.workload, contract.LabelPath, l.path), 1)
	}
	for k := range r.kept {
		if k.proto == collect.Unix {
			w.Add(contract.UnixConnections, contract.Gauge, base(
				contract.LabelWorkload, k.workload, contract.LabelPeer, k.peer, contract.LabelPath, k.path), float64(r.conns[k]))
			continue
		}
		conn := func(kv ...string) contract.Labels {
			l := base(append([]string{
				contract.LabelWorkload, k.workload, contract.LabelProto, k.proto,
				contract.LabelDirection, k.direction, contract.LabelPeer, k.peer,
				contract.LabelPeerHost, k.peerHost, contract.LabelPort, strconv.Itoa(int(k.port)),
			}, kv...)...)
			if k.domain != "" {
				l[contract.LabelPeerDomain] = k.domain
			}
			return l
		}
		w.Add(contract.Connections, contract.Gauge, conn(), float64(r.conns[k]))
		if r.seriesOf(k) == 3 {
			b := r.bytes[k]
			w.Add(contract.ConnectionBytes, contract.Counter, conn(contract.LabelFlow, contract.FlowSent), float64(b[0]))
			w.Add(contract.ConnectionBytes, contract.Counter, conn(contract.LabelFlow, contract.FlowReceived), float64(b[1]))
		}
	}
	for n := range r.names {
		w.Add(contract.PeerName, contract.Gauge, base(
			contract.LabelPeer, n.peer, contract.LabelPeerDomain, n.domain, contract.LabelName, n.name), 1)
	}
	w.Add(contract.ExporterSeries, contract.Gauge, base(), float64(w.Len()+1))
	return w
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

var (
	cgnat     = netip.MustParsePrefix("100.64.0.0/10") // Tailscale and other overlay networks, carrier NAT
	broadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})
)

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

func compareListeners(a, b listenerKey) int {
	return cmp.Or(strings.Compare(a.workload, b.workload), strings.Compare(a.proto, b.proto),
		a.addr.Compare(b.addr), cmp.Compare(a.port, b.port), compareBool(a.host, b.host))
}

func compareKeys(a, b connKey) int {
	return cmp.Or(strings.Compare(a.workload, b.workload), strings.Compare(a.proto, b.proto),
		strings.Compare(a.direction, b.direction), strings.Compare(a.peer, b.peer),
		strings.Compare(a.path, b.path), strings.Compare(a.domain, b.domain), cmp.Compare(a.port, b.port))
}

// sub returns a-b, or a when the counter went backwards.
func sub(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return a - b
}
