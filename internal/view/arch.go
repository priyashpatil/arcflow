package view

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/live"
)

// LensArchitecture shows a network as its services in columns by role, one
// link per pair of services, without hosts; the root lists the networks as
// the service lens does.
const LensArchitecture = "architecture"

// Roles are the architecture lens's columns, left to right: where clients
// come from, the services they reach, the apps behind them, the data stores,
// and what lies outside the network.
var Roles = []string{"entry", "edge", "apps", "data", "external"}

// DefaultPlumbing names the ports whose links the architecture lens hides by
// default, by kind: remote access, name and time services, and the metrics,
// logs and traces every host ships.
var DefaultPlumbing = map[int]string{
	22: "SSH", 53: "DNS", 123: "NTP", 161: "monitoring", 162: "monitoring",
	514: "logs", 6514: "logs", 3100: "logs", 9428: "logs",
	4317: "monitoring", 4318: "monitoring", 8428: "monitoring", 8429: "monitoring",
	9090: "monitoring", 9091: "monitoring", 9093: "monitoring", 9100: "monitoring",
}

// Data stores, by kind, recognised from a workload's name or image words,
// or from the ports it listens on or is reached on.
var (
	dataKinds = map[string]string{
		"redis": "cache", "valkey": "cache", "memcached": "cache", "keydb": "cache", "dragonfly": "cache",
		"rabbitmq": "queue", "kafka": "queue", "nats": "queue", "redpanda": "queue", "mosquitto": "queue", "emqx": "queue",
		"vault": "secrets", "openbao": "secrets",
		"minio": "storage", "garage": "storage", "seaweedfs": "storage",
		"elasticsearch": "search", "opensearch": "search", "meilisearch": "search", "typesense": "search",
	}
	dataPorts = map[int]string{
		5432: "database", 6432: "database", 3306: "database", 27017: "database", 9042: "database", 2379: "database",
		6379: "cache", 11211: "cache", 5672: "queue", 9092: "queue", 4222: "queue", 1883: "queue",
		8200: "secrets", 9200: "search",
	}
)

// noise names the workloads that never get a card: the OS's units and
// jobs, the container runtime, command-line tools, package managers'
// helpers, and cloud guest agents, by base name.
var noise = set("modemmanager", "apport", "apt", "apt-get", "apt-daily", "apt-daily-upgrade", "apt-news", "apt-check",
	"update-notifier", "unattended-upgrade", "cloud-config", "cloud-final", "cloud-init", "cloud-init-local", "dmesg",
	"fwupd", "fwupd-refresh", "networkd-dispatcher", "packagekit", "packagekitd", "esm-cache", "man-db", "user",
	"serial-getty", "docker", "dockerd", "docker-proxy", "docker-compose", "containerd", "containerd-shim",
	"containerd-shim-runc-v2", "runc", "podman", "systemctl", "journalctl", "http", "https", "gpgv", "store", "logrotate",
	"motd-news", "e2scrub-all", "e2scrub-reap", "fstrim", "plocate-updatedb", "mlocate", "sysstat", "sysstat-collect",
	"sysstat-summary", "ua-timer", "ubuntu-advantage", "snap", "thermald", "upower", "accounts-daemon", "atd", "anacron",
	"run-parts", "sh", "bash", "sudo", "sleep", "curl", "wget", "git", "ssh-agent", "tailscaled", "wpa-supplicant",
	"qemu-guest-agent", "rpcbind", "lxcfs", "iscsid", "dm-event", "lvm2-monitor", "kmod", "rsync", "pollinate",
	"certbot", "droplet-agent", "droplet-agent-update", "do-agent", "amazon-ssm-agent", "google-guest-agent",
	"google-osconfig-agent", "waagent", "epmd", "coredns")

// agents ship metrics, logs or traces, as exporters do: their cards and
// links are plumbing.
var agents = set("cadvisor", "promtail", "fluent-bit", "fluentd", "telegraf", "alloy", "grafana-agent", "vector",
	"filebeat", "metricbeat", "auditbeat", "otelcol", "otelcol-contrib", "otel-collector", "datadog-agent",
	"newrelic-infra", "vmagent", "collectd", "netdata", "zabbix-agent", "zabbix-agent2")

// scrapers are the monitoring stack: what collects, stores, queries, shows
// and alerts on metrics, logs and traces. Their links with each other and
// with apps are plumbing, on any port, as are an agent's.
var scrapers = set("prometheus", "victoriametrics", "victoria-metrics", "victorialogs", "victoria-logs", "vmagent",
	"vmalert", "vmauth", "vmselect", "vminsert", "vmstorage", "alertmanager", "thanos", "mimir", "cortex", "loki", "tempo",
	"jaeger", "pyroscope", "grafana", "grafana-agent", "kibana", "chronograf", "alloy", "otelcol", "otelcol-contrib",
	"otel-collector", "telegraf", "datadog-agent", "zabbix-server", "zabbix-proxy", "netdata", "blackbox-exporter",
	"uptime-kuma", "gatus")

// Noise says a workload gets no card: an OS unit, job or tool.
func Noise(n *GNode) bool {
	base := baseName(n.Name)
	return n.Type == "workload" && (base == "" || noise[base] || category(n) == "system")
}

// StandIn is the workload whose card stands for a host in the architecture
// lens, where only gateways are host cards: the one on the host that `from`
// reaches on port, else a workload of the host's one card, leaving out OS
// units, tools and the monitoring stack; nil when there is none.
func StandIn(g *Graph, host, from uuid.UUID, port int) *GNode {
	h := g.Nodes[host]
	if h == nil || h.Type != "host" {
		return nil
	}
	for _, e := range g.Edges {
		if e.From == from && e.Port == port && e.To != host && slices.Contains(g.HostsOf[e.To], h) {
			return g.Nodes[e.To]
		}
	}
	// A group is one card, but for its data stores.
	in := map[uuid.UUID][]int{}
	for _, e := range g.Edges {
		in[e.To] = append(in[e.To], e.Port)
	}
	cards := map[uuid.UUID]*GNode{}
	for _, w := range g.OnHost[host] {
		if Noise(w) || monitors(w) {
			continue
		}
		card := w.ID
		if p := g.Nodes[w.ParentID]; p != nil && p.Type == "group" && storeKind(w, in[w.ID]) == "" {
			card = p.ID
		}
		cards[card] = w
	}
	if len(cards) != 1 {
		return nil
	}
	for _, w := range cards {
		return w
	}
	return nil
}

// storeKind is the data store kind of a workload reached on ports in, if it
// is one. A name or image counts only for a workload that serves, one reached or
// listening, and not for one named as a client or exporter of a store.
func storeKind(w *GNode, in []int) string {
	words := append(strings.Split(baseName(w.Name), "-"), strings.Split(baseName(w.Attrs["image"]), "-")...)
	named := (len(in) > 0 || len(w.Endpoints) > 0) &&
		!slices.ContainsFunc(words, func(s string) bool { return s == "client" || s == "cli" || s == "exporter" })
	for _, word := range words {
		if k := dataKinds[word]; k != "" && named {
			return k
		}
	}
	ports := slices.Clone(in)
	for _, ep := range w.Endpoints {
		if p, err := strconv.Atoi(ep[strings.LastIndexByte(ep, '/')+1:]); err == nil {
			ports = append(ports, p)
		}
	}
	for _, p := range ports {
		if k := dataPorts[p]; k != "" {
			return k
		}
	}
	if named && category(w) == "database" {
		return "database"
	}
	return ""
}

// monitors says a workload is part of the monitoring stack or ships
// metrics, by its name or image, or any word of them, as in
// "grafana-server" or "mcp-victoriametrics".
func monitors(n *GNode) bool {
	if n == nil || n.Type != "workload" {
		return false
	}
	for _, s := range []string{baseName(n.Name), baseName(n.Attrs["image"])} {
		if scrapers[s] || agents[s] || slices.ContainsFunc(strings.Split(s, "-"), func(w string) bool { return scrapers[w] }) {
			return true
		}
	}
	return false
}

// CleanName is a workload's name as the architecture lens shows it: without
// a unit suffix such as ".service" or hash words such as a deploy tool's
// commit, or its image's name when the name is only a hash.
func CleanName(name, image string) string {
	for _, suffix := range []string{".service", ".socket", ".timer"} {
		name = strings.TrimSuffix(name, suffix)
	}
	if words := slices.DeleteFunc(strings.Split(name, "-"), isHash); len(words) > 0 {
		return strings.Join(words, "-")
	}
	return cmp.Or(baseName(image), name)
}

// unit is one card of the architecture lens: a group with the workloads it
// holds, the same-named workloads across hosts, a gateway host, a device,
// or an outside node.
type unit struct {
	v       *vnode
	members []*GNode
	data    string // the data store kind, for one
	port    int    // the data port a device is reached on, which names it
	agent   bool   // an exporter or agent: its links are plumbing
	role    string
}

type archLink struct {
	src, dst  *unit
	ids       map[uuid.UUID]bool
	ports     map[string]bool
	via       map[string]bool
	kinds     map[string]bool // plumbing kinds of its connections
	plumbing  bool            // every connection is plumbing
	traffic   float64
	conns     int
	forwarded bool
	aggregate bool
	reported  bool
}

// architecture builds the architecture lens of network net. A group is one
// card, except that the data stores of a group that also holds other
// workloads get cards of their own, so they sit in the data column. A
// host's own services with the same name are one card across hosts, and
// its OS units and tools none. A host gets a card only as a gateway
// forwarding clients' traffic. A card without links is left out.
func (b *builder) architecture(net *GNode) *Topology {
	g := b.g
	t := &Topology{Depth: DepthInfo{Requested: 1, Used: 1}, Layout: Layout{Direction: "right"},
		Nodes: []Node{}, Edges: []Edge{}, Path: []PathItem{{NodeID: net.ID, Name: b.name(net), Type: net.Type, Status: b.agg(net)}},
		Parent: &Ref{NodeID: net.ID, Key: net.Key, Name: b.name(net)}}
	root := &vnode{g: net, path: LensArchitecture + "/" + net.Key}
	inPorts := map[uuid.UUID][]int{}
	for _, e := range g.Edges {
		inPorts[e.To] = append(inPorts[e.To], e.Port)
	}
	dataKind := func(w *GNode) string { return storeKind(w, inPorts[w.ID]) }

	var units []*unit
	unitOf := map[uuid.UUID]*unit{}
	place := func(u *unit, n *GNode) {
		u.v = &vnode{g: n, parent: root, path: root.path + "/" + n.Key}
		u.v.id = viewID(u.v.path)
	}
	add := func(n *GNode, members []*GNode, data string) *unit {
		u := &unit{members: members, data: data}
		place(u, n)
		units = append(units, u)
		for _, m := range members {
			unitOf[m.ID] = u
		}
		return u
	}
	dropped := map[uuid.UUID]bool{}
	byName := map[string]*unit{}
	var walk func(n *GNode, keep, stores *[]*GNode)
	walk = func(n *GNode, keep, stores *[]*GNode) {
		for _, c := range g.Children[n.ID] {
			switch c.Type {
			case "group":
				*keep = append(*keep, c)
				walk(c, keep, stores)
			case "workload":
				if dataKind(c) != "" {
					*stores = append(*stores, c)
				} else {
					*keep = append(*keep, c)
				}
			}
		}
	}
	for _, c := range g.Children[net.ID] {
		switch c.Type {
		case "group":
			keep, stores := []*GNode{c}, []*GNode{}
			walk(c, &keep, &stores)
			if !slices.ContainsFunc(keep, func(m *GNode) bool { return m.Type == "workload" }) && len(stores) > 0 {
				add(c, append(keep, stores...), dataKind(stores[0]))
				continue
			}
			add(c, keep, "")
			for _, s := range stores {
				add(s, []*GNode{s}, dataKind(s))
			}
		case "host":
			for _, w := range g.Children[c.ID] {
				if w.Type != "workload" {
					continue
				}
				if Noise(w) {
					dropped[w.ID] = true
					continue
				}
				name := b.g.Name(w)
				u := byName[name]
				if u == nil {
					u = add(w, nil, "")
					byName[name] = u
				}
				u.members = append(u.members, w)
				unitOf[w.ID] = u
				u.data = cmp.Or(u.data, dataKind(w))
				u.agent = u.agent || category(w) == "exporter" || agents[baseName(w.Name)] || agents[baseName(w.Attrs["image"])]
			}
		case "workload":
			add(c, []*GNode{c}, dataKind(c))
		case "device":
			u := add(c, []*GNode{c}, "")
			if p := g.DataPort[c.ID]; p != 0 {
				u.data, u.port = dataPorts[p], p
			}
		case "external":
			add(c, []*GNode{c}, "")
		}
	}
	// A merged card stands for its first member by key, so its id and the
	// node an override goes on stay put as hosts come and go.
	for _, u := range byName {
		slices.SortFunc(u.members, func(x, y *GNode) int { return strings.Compare(x.Key, y.Key) })
		place(u, u.members[0])
	}
	// Gateways: hosts that forward clients' traffic to another host.
	for _, e := range g.Edges {
		if g.Nodes[e.From].Attrs["clients"] == "" {
			continue
		}
		for _, p := range g.Pairs[e.ID] {
			if gw := g.Nodes[p.From]; gw != nil && gw.Type == "host" && gw.ParentID == net.ID && p.To != uuid.Nil &&
				p.To != p.From && unitOf[gw.ID] == nil {
				add(gw, []*GNode{gw}, "")
			}
		}
	}

	// end is the card a link's end shows on: its own, its gateway's for a
	// gateway host, or a stub for what lies outside the network; none for a
	// left-out workload or another host.
	stubs := map[string]*vnode{}
	budget := MaxNodes - len(units)
	end := func(n *GNode, host uuid.UUID) *unit {
		for m := n; m != nil; m = g.Nodes[m.ParentID] {
			if u := unitOf[m.ID]; u != nil {
				return u
			}
			if dropped[m.ID] || m.Type == "network" {
				break
			}
		}
		if g.NetworkOf(n) == net {
			return nil
		}
		s := b.stub(n, host, []*GNode{net}, stubs, &budget)
		if s == nil {
			return nil
		}
		if u := unitOf[s.g.ID]; u != nil {
			return u
		}
		u := &unit{v: s, members: []*GNode{s.g}}
		units = append(units, u)
		unitOf[s.g.ID] = u
		return u
	}

	links := map[[2]*unit]*archLink{}
	link := func(src, dst *unit, e *GEdge, p HostPair, forwarded, via bool) {
		if src == nil || dst == nil || src == dst || src.v.stub && dst.v.stub {
			return
		}
		l := links[[2]*unit{src, dst}]
		if l == nil {
			l = &archLink{src: src, dst: dst, ids: map[uuid.UUID]bool{}, ports: map[string]bool{}, via: map[string]bool{},
				kinds: map[string]bool{}, plumbing: true}
			links[[2]*unit{src, dst}] = l
		}
		l.ids[e.ID] = true
		port := e.Proto
		if e.Port != 0 {
			port += "/" + strconv.Itoa(e.Port)
		}
		l.ports[port] = true
		if k := b.req.Plumbing[e.Port]; k != "" && e.Proto != "unix" {
			l.kinds[k] = true
		} else if from := g.Nodes[e.From]; src.agent || dst.agent || monitors(from) || monitors(g.Nodes[e.To]) && from.Attrs["clients"] == "" {
			// Clients reaching a dashboard is a use of it; anything else
			// reaching the monitoring stack is plumbing.
			l.kinds["monitoring"] = true
		} else {
			l.plumbing = false
		}
		if via {
			for _, v := range p.Via {
				l.via[v] = true
			}
		}
		tr := b.h.Live.Pairs[live.Pair{Edge: e.ID, FromHost: p.From, ToHost: p.To}]
		l.traffic += tr.RateBps
		l.conns += tr.Connections
		l.forwarded = l.forwarded || forwarded
		l.reported = l.reported || b.reported(p)
		l.aggregate = l.aggregate || src.v.g.ID != e.From || dst.v.g.ID != e.To
	}
	for _, e := range g.Edges {
		pairs := g.Pairs[e.ID]
		if len(pairs) == 0 {
			pairs = []HostPair{{}}
		}
		from, to := g.Nodes[e.From], g.Nodes[e.To]
		if g.NetworkOf(from) != net && g.NetworkOf(to) != net {
			continue
		}
		// gateway is the host that forwards pair p of clients' traffic to
		// another host, if any.
		gateway := func(p HostPair) *GNode {
			gw := g.Nodes[p.From]
			if from.Attrs["clients"] == "" || gw == nil || gw.Type != "host" || gw.ParentID != net.ID || p.To == uuid.Nil || p.To == p.From {
				return nil
			}
			return gw
		}
		// Clients' traffic a gateway forwards to a host is the same traffic
		// that host sees arriving, maybe at other moments; it runs through
		// the gateway only, so the link stays put whichever end saw it last.
		routed := map[uuid.UUID]bool{}
		for _, p := range pairs {
			if gateway(p) != nil {
				routed[p.To] = true
			}
		}
		for _, p := range pairs {
			gw := gateway(p)
			if gw == nil && routed[p.To] {
				continue
			}
			src, dst := end(from, p.From), end(to, p.To)
			if src == nil || dst == nil {
				continue
			}
			// Clients' traffic a host forwards to another runs through it.
			if gw != nil {
				h := unitOf[gw.ID]
				link(src, h, e, p, true, false)
				link(h, dst, e, p, true, true)
				continue
			}
			link(src, dst, e, p, false, true)
		}
	}

	// Roles: an override, else entry for clients, external for what lies
	// outside, data for data stores, edge for what clients reach, and apps
	// for the rest.
	reached := map[*unit]bool{}
	for _, l := range links {
		if !l.plumbing && l.src.v.g.Attrs["clients"] != "" {
			reached[l.dst] = true
		}
	}
	for _, u := range units {
		n := u.v.g
		switch r := g.Override("node", n.Key, "role"); {
		case slices.Contains(Roles, r):
			u.role = r
		case n.Attrs["clients"] != "":
			u.role = "entry"
		case n.Type == "external" || u.v.stub:
			u.role = "external"
		case u.data != "":
			u.role = "data"
		case reached[u]:
			u.role = "edge"
		default:
			u.role = "apps"
		}
	}

	// A card is kept when it has a link, and is plumbing when every link it
	// has is. Cards that share a name name their host.
	linked, open, names := map[*unit]bool{}, map[*unit]bool{}, map[string]int{}
	for _, l := range links {
		linked[l.src], linked[l.dst] = true, true
		if !l.plumbing {
			open[l.src], open[l.dst] = true, true
		}
	}
	units = slices.DeleteFunc(units, func(u *unit) bool { return !linked[u] })
	for _, u := range units {
		names[b.g.Name(u.v.g)]++
	}
	for _, u := range units {
		n := b.card(u, links, names[b.g.Name(u.v.g)] > 1)
		n.Plumbing = !open[u]
		t.Nodes = append(t.Nodes, n)
	}
	slices.SortFunc(t.Nodes, func(x, y Node) int { return strings.Compare(x.Key, y.Key) })
	for _, l := range links {
		ids := slices.SortedFunc(maps.Keys(l.ids), func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
		e := Edge{
			ID: viewID(l.src.v.id + ">" + l.dst.v.id), Source: l.src.v.id, Target: l.dst.v.id, EdgeIDs: ids,
			Ports: slices.Sorted(maps.Keys(l.ports)), Via: append([]string{}, slices.Sorted(maps.Keys(l.via))...),
			RateBps: l.traffic, Connections: l.conns, Status: StatusHealthy, Aggregate: l.aggregate, Forwarded: l.forwarded,
			Reported: l.reported,
		}
		if l.plumbing {
			e.Hidden = slices.Sorted(maps.Keys(l.kinds))
		}
		if b.unitStatus(l.src) == StatusStale || b.unitStatus(l.dst) == StatusStale {
			e.Status = StatusStale
		}
		if len(ids) == 1 {
			if name := g.Override("edge", g.EdgeByID[ids[0]].Key, "display_name"); name != "" {
				e.Name = &name
			}
		}
		t.Edges = append(t.Edges, e)
	}
	slices.SortFunc(t.Edges, func(x, y Edge) int { return strings.Compare(x.ID, y.ID) })
	t.Alerts = b.alerts(root)
	return t
}

// card is a unit's node: no parent, nothing to open, with its role, the
// stored nodes it stands for, and a caption saying what it is, how many
// hosts it runs on when it stands for one service on several, and its host
// when another card shares its name.
func (b *builder) card(u *unit, links map[[2]*unit]*archLink, shared bool) Node {
	n := u.v.g
	out := Node{
		ID: u.v.id, NodeID: n.ID, Key: n.Key, Type: n.Type, Name: b.g.Name(n), Status: b.unitStatus(u),
		IconURL: b.icon(n), Category: category(n), Role: u.role, Attributes: maps.Clone(n.Attrs),
	}
	if out.Attributes == nil {
		out.Attributes = map[string]string{}
	}
	if u.v.stub {
		out.Type = "stub"
		return out
	}
	var alerts alertSum
	proxy, monitor := false, false
	for _, m := range u.members {
		out.Members = append(out.Members, m.ID)
		alerts = alerts.add(b.alertsOn(m, false))
		proxy = proxy || category(m) == "proxy"
		monitor = monitor || monitors(m)
	}
	// A card shows its hosts' alerts too, as a full disk on a database host.
	for _, h := range b.unitHosts(u) {
		alerts = alerts.add(b.alertsOn(h, false))
	}
	out.AlertCount, out.AlertSeverity = alerts.count, alerts.severity
	if !slices.ContainsFunc(u.members, func(m *GNode) bool { return m.Type != "workload" }) {
		out.Attributes = b.idle(out.Attributes, u.members)
	}
	gateway := false
	for _, l := range links {
		gateway = gateway || l.forwarded && l.src == u
	}
	switch {
	case n.Attrs["clients"] != "":
		out.Attributes["caption"] = "clients"
	case n.Type == "external":
		out.Attributes["caption"] = cmp.Or(n.Attrs["org"], "outside")
	case u.data != "" && u.port == 0:
		out.Attributes["caption"], out.Category = u.data, "database"
	case n.Type == "host" && gateway:
		out.Attributes["caption"] = "gateway"
	case u.port != 0:
		out.Attributes["caption"] = n.Name
	case n.Type == "host" || n.Type == "device":
		out.Attributes["caption"] = n.Type
	case u.agent || monitor && n.Type == "workload":
		out.Attributes["caption"] = "monitoring"
	case proxy:
		out.Attributes["caption"], out.Category = "proxy", "proxy"
	case n.Type == "group":
		services := 0
		for _, m := range u.members {
			if m.Type == "workload" {
				services++
			}
		}
		out.Attributes["caption"] = "app"
		if services > 1 {
			out.Attributes["caption"] = "app · " + strconv.Itoa(services) + " services"
		}
	default:
		out.Attributes["caption"] = "app"
	}
	hosts := map[string]bool{}
	for _, m := range u.members {
		for _, h := range b.hostsUnder(m) {
			hosts[h.Name] = true
		}
	}
	switch {
	case n.Type == "workload" && len(u.members) > 1 && len(hosts) > 1:
		out.Attributes["caption"] += " · ×" + strconv.Itoa(len(hosts)) + " hosts"
	case shared && len(hosts) == 1:
		out.Attributes["caption"] += " · " + slices.Collect(maps.Keys(hosts))[0]
	}
	return out
}

// unitStatus is a card's health: the worst of what it stands for and of
// the hosts it runs on, a host's own for a host, which stands for none of
// its workloads here.
func (b *builder) unitStatus(u *unit) string {
	if u.v.stub {
		return b.agg(u.v.g)
	}
	s := StatusHealthy
	// A card all of whose workloads discovery stopped reporting is stale;
	// otherwise the ones still running speak for it.
	unseen := 0
	for _, m := range u.members {
		switch {
		case b.h.Unseen[m.ID]:
			unseen++
		case b.h.Retired[m.ID]:
		case m.Type == "workload" || m.Type == "device" || m.Type == "external":
			s = Worst(s, b.agg(m))
		default:
			s = Worst(s, cmp.Or(b.h.Own[m.ID], StatusHealthy))
		}
	}
	if unseen > 0 && unseen == len(u.members) {
		s = Worst(s, StatusStale)
	}
	for _, h := range b.unitHosts(u) {
		s = Worst(s, cmp.Or(b.h.Own[h.ID], StatusHealthy))
	}
	return s
}

// unitHosts lists the hosts a card's workloads run on, once each, leaving
// out retired ones and the card's own host members.
func (b *builder) unitHosts(u *unit) []*GNode {
	var out []*GNode
	seen := map[uuid.UUID]bool{}
	for _, m := range u.members {
		seen[m.ID] = seen[m.ID] || m.Type == "host"
	}
	for _, m := range u.members {
		if m.Type != "workload" {
			continue
		}
		for _, h := range b.hostsUnder(m) {
			if !seen[h.ID] && !b.h.Retired[h.ID] {
				seen[h.ID] = true
				out = append(out, h)
			}
		}
	}
	return out
}
