package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/priyashpatil/arcflow/internal/exporter/dns"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Sim plays a scenario: it advances byte counters every second, applies
// events when their time comes, and renders each host's metrics on scrape.
type Sim struct {
	sc        *Scenario
	advertise string // address VictoriaMetrics scrapes the simulator at
	start     time.Time

	mu      sync.Mutex
	elapsed time.Duration
	applied int                // events applied so far, in order
	down    map[string]bool    // host name -> stopped
	left    map[string]bool    // host name -> removed from service discovery
	factor  map[string]float64 // "<host>/<workload>" -> traffic multiplier
	sent    []float64          // per connection: bytes client to server
	recv    []float64          // per connection: bytes server to client
}

func newSim(sc *Scenario, advertise string) *Sim {
	return &Sim{
		sc:        sc,
		advertise: advertise,
		start:     time.Now(),
		down:      map[string]bool{},
		left:      map[string]bool{},
		factor:    map[string]float64{},
		sent:      make([]float64, len(sc.Connections)),
		recv:      make([]float64, len(sc.Connections)),
	}
}

// run ticks every second until stop closes.
func (s *Sim) run(stop <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	last := time.Now()
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			s.tick(now.Sub(s.start), now.Sub(last).Seconds())
			last = now
		}
	}
}

func (s *Sim) tick(elapsed time.Duration, dt float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.elapsed = elapsed
	for s.applied < len(s.sc.Events) && time.Duration(s.sc.Events[s.applied].At) <= elapsed {
		s.apply(s.sc.Events[s.applied])
		s.applied++
	}
	for i, c := range s.sc.Connections {
		if !s.flowing(c) {
			continue
		}
		f := s.factorOf(c.From)
		s.sent[i] += c.SentBps * f * dt
		s.recv[i] += c.ReceivedBps * f * dt
	}
}

func (s *Sim) apply(e Event) {
	switch e.Action {
	case "down":
		s.down[e.Host] = true
		slog.Info("Host stopped", "at", time.Duration(e.At), "host", e.Host)
	case "up":
		s.down[e.Host] = false
		slog.Info("Host started", "at", time.Duration(e.At), "host", e.Host)
	case "leave":
		s.left[e.Host] = true
		slog.Info("Host left service discovery", "at", time.Duration(e.At), "host", e.Host)
	case "traffic":
		s.factor[e.From] = e.Factor
		slog.Info("Traffic changed", "at", time.Duration(e.At), "from", e.From, "factor", e.Factor)
	}
}

// active reports whether a host exists at this moment: joined, not left,
// not stopped.
func (s *Sim) active(h *Host) bool {
	return h != nil && time.Duration(h.JoinAt) <= s.elapsed && !s.left[h.Name] && !s.down[h.Name]
}

func (s *Sim) flowing(c Connection) bool {
	if !outsider(c.From) {
		h, _, _ := s.sc.workload(c.From)
		if !s.active(h) {
			return false
		}
	}
	if c.Via != "" && !s.active(s.sc.host(c.Via)) {
		return false
	}
	ep, _ := s.sc.resolve(c.To, c.Proto)
	return ep.host == nil || s.active(ep.host)
}

func (s *Sim) factorOf(from string) float64 {
	if f, ok := s.factor[from]; ok {
		return f
	}
	return 1
}

// metrics renders one host's /metrics as its exporter would.
func (s *Sim) metrics(h *Host) *contract.Writer {
	w := contract.NewWriter()
	base := func(extra contract.Labels) contract.Labels {
		l := contract.Labels{contract.LabelHost: h.Name, contract.LabelNetwork: s.sc.Network}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}

	w.Add(contract.ExporterInfo, contract.Gauge, base(contract.Labels{
		contract.LabelContract: contract.Version,
		contract.LabelVersion:  "sim",
		contract.LabelMode:     contract.ModeStandard,
	}), 1)
	var prefix string
	if h.Prefix.IsValid() {
		prefix = h.Prefix.String()
	}
	w.Add(contract.HostAddress, contract.Gauge, base(contract.Labels{
		contract.LabelInterface: "eth0", contract.LabelAddress: h.Address, contract.LabelScope: contract.ScopeNetwork,
		contract.LabelPrefix: prefix,
	}), 1)
	for _, i := range slices.Sorted(maps.Keys(h.Interfaces)) {
		p := netip.MustParsePrefix(h.Interfaces[i])
		w.Add(contract.HostAddress, contract.Gauge, base(contract.Labels{
			contract.LabelInterface: i, contract.LabelAddress: p.Addr().String(), contract.LabelScope: contract.ScopeNetwork,
			contract.LabelPrefix: p.Masked().String(),
		}), 1)
	}
	w.Add(contract.HostAddress, contract.Gauge, base(contract.Labels{
		contract.LabelInterface: "lo", contract.LabelAddress: "127.0.0.1", contract.LabelScope: contract.ScopeHost,
	}), 1)

	for _, key := range h.Timers {
		w.Add(contract.WorkloadTrigger, contract.Gauge, base(contract.Labels{
			contract.LabelWorkload: key, contract.LabelKind: contract.TriggerTimer,
			contract.LabelName: strings.TrimSuffix(path.Base(key), ".service") + ".timer",
		}), 1)
	}
	for _, key := range h.Running {
		w.Add(contract.WorkloadRunning, contract.Gauge, base(contract.Labels{contract.LabelWorkload: key}), 1)
	}
	for _, wl := range h.Workloads {
		w.Add(contract.WorkloadInfo, contract.Gauge, base(contract.Labels{
			contract.LabelWorkload: wl.Key, contract.LabelKind: wl.Kind, contract.LabelGroup: wl.Group,
			contract.LabelRole: wl.Role, contract.LabelName: wl.Name, contract.LabelImage: wl.Image,
		}), 1)
		for _, l := range wl.Listen {
			proto, port, _ := parseListen(l)
			w.Add(contract.Listener, contract.Gauge, base(contract.Labels{
				contract.LabelWorkload: wl.Key, contract.LabelProto: proto, contract.LabelAddress: "0.0.0.0",
				contract.LabelPort: strconv.Itoa(port), contract.LabelNetns: contract.NetnsHost,
			}), 1)
		}
	}

	// Connections aggregate per workload, direction, peer, and port, as the
	// exporter does.
	type key struct{ workload, proto, direction, peer, port, domain string }
	type agg struct{ count, sent, recv float64 }
	conns := map[key]*agg{}
	add := func(k key, count int, sent, recv float64) {
		a := conns[k]
		if a == nil {
			a = &agg{}
			conns[k] = a
		}
		a.count += float64(count)
		a.sent += sent
		a.recv += recv
	}
	for i, c := range s.sc.Connections {
		if c.Alternate && s.elapsed/(30*time.Second)%2 == 1 {
			c.Via = ""
		}
		ep, _ := s.sc.resolve(c.To, c.Proto)
		port := strconv.Itoa(ep.port)
		flowing := s.flowing(c)
		count := c.Count
		if !flowing {
			count = 0
		}
		if c.Via == h.Name {
			add(key{c.From, c.Proto, contract.DirectionForwarded, ep.peer, port, ""}, count, s.sent[i], s.recv[i])
		}
		if !outsider(c.From) {
			ch, cw, _ := s.sc.workload(c.From)
			if ch == h {
				k := key{cw.Key, c.Proto, contract.DirectionOutbound, ep.peer, port, dns.Domain(c.Name)}
				add(k, count, s.sent[i], s.recv[i])
				if k.domain != "" && flowing {
					w.Add(contract.PeerName, contract.Gauge, base(contract.Labels{
						contract.LabelPeer: ep.peer, contract.LabelPeerDomain: k.domain, contract.LabelName: c.Name,
					}), 1)
				}
			}
		}
		if ep.host == h {
			peer := c.From
			switch {
			case c.Via != "":
				peer = s.sc.host(c.Via).Address
			case !outsider(c.From):
				ch, _, _ := s.sc.workload(c.From)
				peer = ch.Address
			}
			add(key{ep.workload.Key, c.Proto, contract.DirectionInbound, peer, port, ""}, count, s.recv[i], s.sent[i])
		}
	}
	for k, a := range conns {
		l := contract.Labels{
			contract.LabelWorkload: k.workload, contract.LabelProto: k.proto, contract.LabelDirection: k.direction,
			contract.LabelPeer: k.peer, contract.LabelPeerHost: "", contract.LabelPort: k.port,
		}
		if k.domain != "" {
			l[contract.LabelPeerDomain] = k.domain
		}
		w.Add(contract.Connections, contract.Gauge, base(l), a.count)
		sent, recv := base(l), base(l)
		sent[contract.LabelFlow] = contract.FlowSent
		recv[contract.LabelFlow] = contract.FlowReceived
		w.Add(contract.ConnectionBytes, contract.Counter, sent, math.Floor(a.sent))
		w.Add(contract.ConnectionBytes, contract.Counter, recv, math.Floor(a.recv))
	}

	w.Add(contract.ExporterSeries, contract.Gauge, base(nil), float64(w.Len()+1))
	return w
}

// sdTarget is one entry of Prometheus HTTP service discovery.
type sdTarget struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

func (s *Sim) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hosts/{name}/metrics", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		h := s.sc.host(r.PathValue("name"))
		if h == nil || time.Duration(h.JoinAt) > s.elapsed || s.left[h.Name] {
			http.NotFound(w, r)
			return
		}
		if s.down[h.Name] {
			http.Error(w, "host is down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		s.metrics(h).WriteTo(w)
	})
	mux.HandleFunc("GET /devices/{name}/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintf(w, "# TYPE sim_device_info gauge\nsim_device_info{device=%q} 1\n", r.PathValue("name"))
	})
	mux.HandleFunc("GET /sd/hosts", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		targets := []sdTarget{}
		for i := range s.sc.Hosts {
			h := &s.sc.Hosts[i]
			if time.Duration(h.JoinAt) > s.elapsed || s.left[h.Name] {
				continue
			}
			labels := map[string]string{
				"__metrics_path__": "/hosts/" + h.Name + "/metrics",
				"instance":         h.Address + ":9810",
			}
			for k, v := range h.Labels {
				labels[k] = v
			}
			targets = append(targets, sdTarget{[]string{s.advertise}, labels})
		}
		json.NewEncoder(w).Encode(targets)
	})
	mux.HandleFunc("GET /sd/devices", func(w http.ResponseWriter, r *http.Request) {
		targets := []sdTarget{}
		for _, d := range s.sc.Devices {
			targets = append(targets, sdTarget{[]string{s.advertise}, map[string]string{
				"__metrics_path__": "/devices/" + d.Name + "/metrics",
				"instance":         d.Address + ":" + strconv.Itoa(d.Port),
			}})
		}
		json.NewEncoder(w).Encode(targets)
	})
	return mux
}
