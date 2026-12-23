// Package registry turns collector samples into contract v1alpha1 metrics:
// it names each socket's workload, classifies its direction and peer,
// aggregates per workload, peer, and port, and accumulates byte counters
// that never reset while the exporter runs.
package registry

import (
	"io"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/priyashpatil/arcflow/internal/exporter/collect"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
	"github.com/priyashpatil/arcflow/internal/exporter/workload"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Options are the publishing choices from the exporter's flags.
type Options struct {
	Host, Network, Version string
	PublicPeers            bool // keep outbound public addresses
	ExcludePorts           filter.Ports
}

type connKey struct {
	workload, direction, peer, peerHost string
	port                                uint16
}

type listenerKey struct {
	workload string
	addr     netip.Addr
	port     uint16
	host     bool // in the host's namespace
}

type sockKey struct{ ns, cookie uint64 }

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

	mu        sync.Mutex
	addrs     []collect.Addr
	workloads map[string]workload.Workload
	listeners map[listenerKey]bool
	conns     map[connKey]int        // established connections at the last sample
	bytes     map[connKey]*[2]uint64 // sent, received; never reset
	last      map[sockKey][2]uint64  // per open socket, counts already added
	errors    map[string]uint64      // per collector
	filtered  map[string]uint64      // per collector
}

// New returns an empty registry.
func New(opt Options) *Registry {
	return &Registry{
		opt:       opt,
		workloads: map[string]workload.Workload{},
		listeners: map[listenerKey]bool{},
		conns:     map[connKey]int{},
		bytes:     map[connKey]*[2]uint64{},
		last:      map[sockKey][2]uint64{},
		errors:    map[string]uint64{},
		filtered:  map[string]uint64{},
	}
}

// Error counts a failure in collector.
func (r *Registry) Error(collector string) {
	r.mu.Lock()
	r.errors[collector]++
	r.mu.Unlock()
}

type listener struct {
	addr     netip.Addr
	port     uint16
	workload string
}

// Update applies one sample. resolve names a PID's workload; it is called
// before the lock is taken, since it may call the container runtime.
func (r *Registry) Update(s collect.Snapshot, resolve func(pid int) (workload.Workload, error)) {
	named := map[int]workload.Workload{}
	resolveErrs := 0
	owner := func(inode uint32) (workload.Workload, bool) {
		pid, ok := s.Owners[inode]
		if !ok || inode == 0 {
			return workload.Workload{}, false
		}
		w, ok := named[pid]
		if !ok {
			var err error
			if w, err = resolve(pid); err != nil {
				resolveErrs++
			}
			named[pid] = w
		}
		return w, true
	}

	// Pass 1: listeners, address owners, and local client endpoints.
	listeners := map[uint64][]listener{} // namespace -> listeners
	addrNS := map[netip.Addr]uint64{}    // non-loopback address -> namespace
	endpoints := map[endpoint]string{}   // client endpoint -> workload
	endpointKey := func(ns uint64, ap netip.AddrPort) endpoint {
		if !ap.Addr().IsLoopback() {
			ns = 0
		}
		return endpoint{ns, ap}
	}
	var hostAddrs []collect.Addr
	for _, ns := range s.Namespaces {
		for _, a := range ns.Addrs {
			if !a.IP.IsLoopback() {
				addrNS[a.IP] = ns.Inode
			}
			if ns.Host {
				hostAddrs = append(hostAddrs, a)
			}
		}
		for _, so := range ns.Sockets {
			w, ok := owner(so.Inode)
			if !ok {
				continue
			}
			if so.State == collect.StateListen {
				listeners[ns.Inode] = append(listeners[ns.Inode], listener{so.Local.Addr(), so.Local.Port(), w.Key})
			} else {
				endpoints[endpointKey(ns.Inode, so.Local)] = w.Key
			}
		}
	}
	listening := func(ns uint64, ip netip.Addr, port uint16) (string, bool) {
		for _, l := range listeners[ns] {
			if l.port == port && (l.addr == ip || l.addr.IsUnspecified()) {
				return l.workload, true
			}
		}
		return "", false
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

	// Pass 2: classify and aggregate.
	type delta struct {
		key        connKey
		sent, recv uint64
	}
	var deltas []delta
	conns := map[connKey]int{}
	curListeners := map[listenerKey]bool{}
	workloads := map[string]workload.Workload{}
	last := map[sockKey][2]uint64{}
	filtered := 0

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ns := range s.Namespaces {
		for _, so := range ns.Sockets {
			w, ok := owner(so.Inode)
			if !ok {
				continue
			}
			if so.State == collect.StateListen {
				port := servicePort(so.Local)
				if r.opt.ExcludePorts.Excludes(port) {
					filtered++
					continue
				}
				curListeners[listenerKey{w.Key, so.Local.Addr(), port, ns.Host}] = true
				keepOldest(workloads, w)
				continue
			}

			k := connKey{workload: w.Key}
			if _, in := listening(ns.Inode, so.Local.Addr(), so.Local.Port()); in {
				k.direction, k.port = contract.DirectionInbound, servicePort(so.Local)
				if peer, ok := endpoints[endpointKey(ns.Inode, so.Remote)]; ok {
					k.peer, k.peerHost = peer, r.opt.Host
				} else {
					k.peer = classify(so.Remote.Addr(), false)
				}
			} else {
				k.direction, k.port = contract.DirectionOutbound, so.Remote.Port()
				target, local := ns.Inode, so.Remote.Addr().IsLoopback()
				if m, ok := addrNS[so.Remote.Addr()]; ok {
					target, local = m, true
				}
				peer, found := "", false
				if local {
					peer, found = listening(target, so.Remote.Addr(), so.Remote.Port())
				}
				if found {
					k.peer, k.peerHost = peer, r.opt.Host
				} else {
					k.peer = classify(so.Remote.Addr(), true)
				}
			}
			if r.opt.ExcludePorts.Excludes(k.port) {
				filtered++
				continue
			}

			keepOldest(workloads, w)
			if so.State == collect.StateEstablished {
				conns[k]++
			}
			sk := sockKey{ns.Inode, so.Cookie}
			prev := r.last[sk]
			cur := [2]uint64{so.BytesSent, so.BytesReceived}
			last[sk] = cur
			deltas = append(deltas, delta{k, sub(cur[0], prev[0]), sub(cur[1], prev[1])})
		}
	}

	for _, d := range deltas {
		b := r.bytes[d.key]
		if b == nil {
			b = &[2]uint64{}
			r.bytes[d.key] = b
		}
		b[0] += d.sent
		b[1] += d.recv
	}
	for k := range r.conns {
		r.conns[k] = 0
	}
	for k, n := range conns {
		r.conns[k] = n
	}
	for k, w := range workloads {
		if old, ok := r.workloads[k]; !ok || w.Started.Before(old.Started) || old.Started.IsZero() {
			r.workloads[k] = w
		}
	}
	r.addrs, r.listeners, r.last = hostAddrs, curListeners, last
	r.filtered["tcp"] += uint64(filtered)
	r.errors["workloads"] += uint64(resolveErrs)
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
	for _, c := range []string{"tcp", "workloads"} {
		w.Add(contract.ExporterCollectErrors, contract.Counter, base(contract.LabelCollector, c), float64(r.errors[c]))
	}
	w.Add(contract.ExporterFiltered, contract.Counter, base(contract.LabelCollector, "tcp"), float64(r.filtered["tcp"]))
	w.Add(contract.ExporterTruncated, contract.Counter, base(contract.LabelCollector, "tcp"), 0)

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
			contract.LabelWorkload, l.workload, contract.LabelProto, contract.ProtoTCP,
			contract.LabelAddress, l.addr.String(), contract.LabelPort, strconv.Itoa(int(l.port)),
			contract.LabelNetns, netns), 1)
	}
	for k, b := range r.bytes {
		conn := func(kv ...string) contract.Labels {
			return base(append([]string{
				contract.LabelWorkload, k.workload, contract.LabelProto, contract.ProtoTCP,
				contract.LabelDirection, k.direction, contract.LabelPeer, k.peer,
				contract.LabelPeerHost, k.peerHost, contract.LabelPort, strconv.Itoa(int(k.port)),
			}, kv...)...)
		}
		w.Add(contract.Connections, contract.Gauge, conn(), float64(r.conns[k]))
		w.Add(contract.ConnectionBytes, contract.Counter, conn(contract.LabelFlow, contract.FlowSent), float64(b[0]))
		w.Add(contract.ConnectionBytes, contract.Counter, conn(contract.LabelFlow, contract.FlowReceived), float64(b[1]))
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

var cgnat = netip.MustParsePrefix("100.64.0.0/10") // Tailscale, NetBird, carrier NAT

func keepOldest(m map[string]workload.Workload, w workload.Workload) {
	if old, ok := m[w.Key]; !ok || (!w.Started.IsZero() && w.Started.Before(old.Started)) {
		m[w.Key] = w
	}
}

// sub returns a-b, or a when the counter went backwards.
func sub(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return a - b
}
