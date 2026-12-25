package main

import (
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Scenario is one simulated network, read from lab/scenarios/*.yaml.
type Scenario struct {
	Network     string       `yaml:"network"`
	Hosts       []Host       `yaml:"hosts"`
	Devices     []Device     `yaml:"devices"`
	Connections []Connection `yaml:"connections"`
	Events      []Event      `yaml:"events"`
	// EveryHost adds its workloads and connections to every host, as the
	// same units run across a fleet; {host} in a key, name, from or to
	// stands for the host's name.
	EveryHost struct {
		Workloads   []Workload   `yaml:"workloads"`
		Connections []Connection `yaml:"connections"`
	} `yaml:"every_host"`
}

// Host is a machine running an arcflow-exporter.
type Host struct {
	Name string `yaml:"name"`
	// Address is eth0's, optionally with its prefix length, as in
	// 10.0.0.11/24; Prefix holds the subnet then.
	Address string       `yaml:"address"`
	Prefix  netip.Prefix `yaml:"-"`
	// Interfaces are further addresses by interface, each with its prefix
	// length, such as eth1: 198.51.100.11/20.
	Interfaces map[string]string `yaml:"interfaces"`
	Labels     map[string]string `yaml:"labels"` // target labels from service discovery
	JoinAt     Duration          `yaml:"join_at"`
	Workloads  []Workload        `yaml:"workloads"`
	// Timers are the workload keys enabled systemd timers start.
	Timers []string `yaml:"timers"`
	// Running are the workload keys with a process whether or not they hold
	// sockets.
	Running []string `yaml:"running"`
}

// Workload is one service on a host.
type Workload struct {
	Key    string   `yaml:"key"`
	Kind   string   `yaml:"kind"`
	Group  string   `yaml:"group"`
	Role   string   `yaml:"role"`
	Name   string   `yaml:"name"`
	Image  string   `yaml:"image"`
	Listen []string `yaml:"listen"` // "tcp/5432"
}

// Device is a Prometheus target without an exporter, such as a switch
// scraped by snmp_exporter.
type Device struct {
	Name    string `yaml:"name"`
	Address string `yaml:"address"`
	Port    int    `yaml:"port"`
}

// Connection is steady traffic from a client to a server.
//
// From is "<host>/<workload key>", or a client outside the network:
// "public", an address, or "clients/<name>", a group an exporter's fold rule
// publishes. To is "<host>:<port>", "<ip>:<port>" for a peer without an
// exporter, or "public:<port>". Via is a host that forwards a client group's
// traffic to To, masquerading it as its own address. Name is the DNS name
// the client dialed a public server by, as the exporter's DNS collector
// would learn it. Alternate, with Via, has the clients reach To directly
// every other 30 s, so the gateway reports the flow only half the time.
type Connection struct {
	From        string  `yaml:"from"`
	To          string  `yaml:"to"`
	Via         string  `yaml:"via"`
	Alternate   bool    `yaml:"alternate"`
	Name        string  `yaml:"name"`
	Proto       string  `yaml:"proto"`
	Count       int     `yaml:"connections"`
	SentBps     float64 `yaml:"sent_bps"`     // bytes per second, client to server
	ReceivedBps float64 `yaml:"received_bps"` // bytes per second, server to client
}

// Event changes the scenario at a point in time.
type Event struct {
	At     Duration `yaml:"at"`
	Action string   `yaml:"action"` // down, up, leave, traffic
	Host   string   `yaml:"host"`   // down, up, leave
	From   string   `yaml:"from"`   // traffic: connections from this "<host>/<workload>"
	Factor float64  `yaml:"factor"` // traffic: multiplier on their rates
}

// Duration is a time.Duration written as "90s" or "2m" in YAML.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	*d = Duration(v)
	return nil
}

// endpoint is the resolved server side of a connection.
type endpoint struct {
	host     *Host     // nil when the server has no exporter
	workload *Workload // nil when the server has no exporter
	peer     string    // the server as the client's exporter sees it: IP or "public"
	port     int
}

func loadScenario(path string) (*Scenario, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Scenario
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s.expand()
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

// expand copies EveryHost's workloads and connections onto each host.
func (s *Scenario) expand() {
	for i := range s.Hosts {
		h := &s.Hosts[i]
		on := strings.NewReplacer("{host}", h.Name).Replace
		for _, w := range s.EveryHost.Workloads {
			w.Key, w.Name, w.Listen = on(w.Key), on(w.Name), slices.Clone(w.Listen)
			h.Workloads = append(h.Workloads, w)
		}
		for _, c := range s.EveryHost.Connections {
			c.From, c.To = on(c.From), on(c.To)
			s.Connections = append(s.Connections, c)
		}
	}
}

func (s *Scenario) validate() error {
	if s.Network == "" {
		return fmt.Errorf("network is required")
	}
	for i := range s.Hosts {
		h := &s.Hosts[i]
		if p, err := netip.ParsePrefix(h.Address); err == nil {
			h.Address, h.Prefix = p.Addr().String(), p.Masked()
		}
		if _, err := netip.ParseAddr(h.Address); err != nil {
			return fmt.Errorf("host %q: %w", h.Name, err)
		}
		for i, a := range h.Interfaces {
			if _, err := netip.ParsePrefix(a); err != nil {
				return fmt.Errorf("host %q interface %q: %w", h.Name, i, err)
			}
		}
		for _, w := range h.Workloads {
			for _, l := range w.Listen {
				if _, _, err := parseListen(l); err != nil {
					return fmt.Errorf("host %q workload %q: %w", h.Name, w.Key, err)
				}
			}
		}
	}
	for i := range s.Connections {
		c := &s.Connections[i]
		if c.Proto == "" {
			c.Proto = "tcp"
		}
		if c.Count == 0 {
			c.Count = 1
		}
		if !outsider(c.From) {
			if _, _, err := s.workload(c.From); err != nil {
				return fmt.Errorf("connection %d: %w", i, err)
			}
		}
		if c.Via != "" && (s.host(c.Via) == nil || !strings.HasPrefix(c.From, contract.PeerClients)) {
			return fmt.Errorf("connection %d: via needs a known host and a client group", i)
		}
		if c.Alternate && c.Via == "" {
			return fmt.Errorf("connection %d: alternate needs via", i)
		}
		if _, err := s.resolve(c.To, c.Proto); err != nil {
			return fmt.Errorf("connection %d: %w", i, err)
		}
	}
	for _, e := range s.Events {
		switch e.Action {
		case "down", "up", "leave":
			if s.host(e.Host) == nil {
				return fmt.Errorf("event at %s: unknown host %q", time.Duration(e.At), e.Host)
			}
		case "traffic":
			if _, _, err := s.workload(e.From); err != nil {
				return fmt.Errorf("event at %s: %w", time.Duration(e.At), err)
			}
		default:
			return fmt.Errorf("event at %s: unknown action %q", time.Duration(e.At), e.Action)
		}
	}
	return nil
}

// outsider reports whether a connection's From is a client outside the
// network rather than a workload.
func outsider(from string) bool {
	_, err := netip.ParseAddr(from)
	return from == contract.PeerPublic || strings.HasPrefix(from, contract.PeerClients) || err == nil
}

func (s *Scenario) host(name string) *Host {
	for i := range s.Hosts {
		if s.Hosts[i].Name == name {
			return &s.Hosts[i]
		}
	}
	return nil
}

// workload resolves "<host>/<workload key>".
func (s *Scenario) workload(ref string) (*Host, *Workload, error) {
	name, key, ok := strings.Cut(ref, "/")
	h := s.host(name)
	if !ok || h == nil {
		return nil, nil, fmt.Errorf("unknown host in %q", ref)
	}
	for i := range h.Workloads {
		if h.Workloads[i].Key == key {
			return h, &h.Workloads[i], nil
		}
	}
	return nil, nil, fmt.Errorf("unknown workload in %q", ref)
}

// resolve turns a connection's To into the server endpoint.
func (s *Scenario) resolve(to, proto string) (endpoint, error) {
	target, portStr, ok := strings.Cut(to, ":")
	port, err := strconv.Atoi(portStr)
	if !ok || err != nil {
		return endpoint{}, fmt.Errorf("to %q: want <host>:<port>", to)
	}
	if target == "public" {
		return endpoint{peer: "public", port: port}, nil
	}
	if h := s.host(target); h != nil {
		for i := range h.Workloads {
			for _, l := range h.Workloads[i].Listen {
				p, n, _ := parseListen(l)
				if p == proto && n == port {
					return endpoint{host: h, workload: &h.Workloads[i], peer: h.Address, port: port}, nil
				}
			}
		}
		return endpoint{}, fmt.Errorf("to %q: nothing on %s listens on %s/%d", to, target, proto, port)
	}
	if _, err := netip.ParseAddr(target); err != nil {
		return endpoint{}, fmt.Errorf("to %q: unknown host", to)
	}
	return endpoint{peer: target, port: port}, nil
}

func parseListen(l string) (string, int, error) {
	proto, portStr, ok := strings.Cut(l, "/")
	port, err := strconv.Atoi(portStr)
	if !ok || err != nil || (proto != "tcp" && proto != "udp") {
		return "", 0, fmt.Errorf("listen %q: want tcp/<port> or udp/<port>", l)
	}
	return proto, port, nil
}
