package registry

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/priyashpatil/arcflow/internal/exporter/collect"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
	"github.com/priyashpatil/arcflow/internal/exporter/ports"
	"github.com/priyashpatil/arcflow/internal/exporter/workload"
)

func ap(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

// A host running web (host namespace, :80), and two containers on a bridge:
// cache listening on 6379 and api connecting to it, to a public API, and to
// DNS.
func snapshot(apiToCacheSent uint64) collect.Snapshot {
	host := collect.Namespace{Inode: 1, Host: true,
		Addrs: []collect.Addr{
			{Interface: "lo", IP: netip.MustParseAddr("127.0.0.1")},
			{Interface: "eth0", IP: netip.MustParseAddr("10.0.0.5"), Prefix: netip.MustParsePrefix("10.0.0.0/24")},
			{Interface: "br-1", IP: netip.MustParseAddr("172.18.0.1")},
		},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("0.0.0.0:80"), Inode: 10},
			{Cookie: 1, State: collect.StateEstablished, Local: ap("10.0.0.5:80"), Remote: ap("8.8.4.4:51000"), Inode: 11, BytesSent: 900, BytesReceived: 100},
		},
	}
	cache := collect.Namespace{Inode: 2,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.2")}},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("0.0.0.0:6379"), Inode: 20},
			{Cookie: 2, State: collect.StateEstablished, Local: ap("172.18.0.2:6379"), Remote: ap("172.18.0.3:40000"), Inode: 21, BytesSent: 50, BytesReceived: apiToCacheSent},
		},
	}
	api := collect.Namespace{Inode: 3,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.3")}},
		Sockets: []collect.Socket{
			{Cookie: 3, State: collect.StateEstablished, Local: ap("172.18.0.3:40000"), Remote: ap("172.18.0.2:6379"), Inode: 30, BytesSent: apiToCacheSent, BytesReceived: 50},
			{Cookie: 4, State: collect.StateEstablished, Local: ap("172.18.0.3:40001"), Remote: ap("1.1.1.1:443"), Inode: 31, BytesSent: 5, BytesReceived: 7},
			{Cookie: 5, State: collect.StateEstablished, Local: ap("172.18.0.3:40002"), Remote: ap("10.0.0.2:53"), Inode: 32},
			// Docker's resolver, owned by dockerd from the host namespace.
			{State: collect.StateListen, Local: ap("127.0.0.11:37295"), Inode: 40},
		},
	}
	return collect.Snapshot{
		Namespaces: []collect.Namespace{host, cache, api},
		Owners:     map[uint32]int{10: 100, 11: 100, 20: 200, 21: 200, 30: 300, 31: 300, 32: 300, 40: 400},
	}
}

func resolve(pid int) (workload.Workload, error) {
	return map[int]workload.Workload{
		100: {Key: "systemd/h1/nginx.service", Kind: "systemd", Name: "nginx.service"},
		200: {Key: "compose/shop/cache", Kind: "compose", Group: "shop", Name: "cache", Image: "redis:7"},
		300: {Key: "compose/shop/api", Kind: "compose", Group: "shop", Name: "api"},
		400: {Key: "process/h1/dockerd", Kind: "process", Name: "dockerd"},
	}[pid], nil
}

const common = `host="h1",network="lab"`

func dnsPortDropped() filter.Set {
	p, _ := filter.ParsePorts("53")
	return filter.Set{Ports: p}
}

func scrape(r *Registry) string {
	var out strings.Builder
	r.WriteTo(&out)
	return out.String()
}

func expect(t *testing.T, got string, want, absent []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w+"\n") {
			t.Errorf("missing %s", w)
		}
	}
	for _, a := range absent {
		if strings.Contains(got, a) {
			t.Errorf("unexpected %s", a)
		}
	}
	if t.Failed() {
		t.Log(got)
	}
}

func TestUpdateClassifiesAndAccumulates(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped()})
	r.Update(snapshot(1000), resolve)
	r.Update(snapshot(1500), resolve) // same sockets, 500 more bytes

	expect(t, scrape(r), []string{
		// Container to container resolves to the listener's workload, both ways.
		`arcflow_connection_bytes_total{direction="outbound",flow="sent",` + common + `,peer="compose/shop/cache",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/api"} 1500`,
		`arcflow_connection_bytes_total{direction="inbound",flow="received",` + common + `,peer="compose/shop/api",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/cache"} 1500`,
		// Public peers collapse in both directions.
		`arcflow_connections{direction="outbound",` + common + `,peer="public",peer_host="",port="443",proto="tcp",workload="compose/shop/api"} 1`,
		`arcflow_connection_bytes_total{direction="inbound",flow="sent",` + common + `,peer="public",peer_host="",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 900`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="host",network="lab",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 1`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="private",network="lab",port="6379",proto="tcp",workload="compose/shop/cache"} 1`,
		`arcflow_host_address{address="172.18.0.1",host="h1",interface="br-1",network="lab",prefix="",scope="host"} 1`,
		`arcflow_host_address{address="10.0.0.5",host="h1",interface="eth0",network="lab",prefix="10.0.0.0/24",scope="network"} 1`,
		// DNS, Docker's resolver included, is dropped and counted.
		`arcflow_exporter_filtered_total{collector="tcp",` + common + `} 4`,
	}, []string{`port="53"`, "dockerd"})
}

// With public prefixes, an outbound public peer is its /24 network, and an
// inbound one stays public.
func TestPublicPrefixes(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped(), PublicPrefixes: true})
	r.Update(snapshot(1000), resolve)
	expect(t, scrape(r), []string{
		`arcflow_connections{direction="outbound",` + common + `,peer="1.1.1.0/24",peer_host="",port="443",proto="tcp",workload="compose/shop/api"} 1`,
		`arcflow_connection_bytes_total{direction="inbound",flow="sent",` + common + `,peer="public",peer_host="",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 900`,
	}, []string{`peer="1.1.1.1"`})
}

type names map[string]string

func (n names) Lookup(a netip.Addr) (string, bool) { s, ok := n[a.String()]; return s, ok }

// With names, an outbound public peer carries the domain it was dialed by,
// and the full name is published beside it; inbound and private peers
// carry none.
func TestPeerDomains(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped(),
		Names: names{"1.1.1.1": "one.one.one.one", "8.8.4.4": "dns.google", "172.18.0.2": "cache.lan"}})
	r.Update(snapshot(1000), resolve)
	expect(t, scrape(r), []string{
		`arcflow_connections{direction="outbound",` + common + `,peer="public",peer_domain="one.one",peer_host="",port="443",proto="tcp",workload="compose/shop/api"} 1`,
		`arcflow_peer_name{host="h1",name="one.one.one.one",network="lab",peer="public",peer_domain="one.one"} 1`,
		`arcflow_connection_bytes_total{direction="inbound",flow="sent",` + common + `,peer="public",peer_host="",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 900`,
	}, []string{"dns.google", "cache.lan"})
}

func TestFilters(t *testing.T) {
	set := dnsPortDropped()
	set.WorkloadExclude, _ = filter.ParseRegexp("/cache$")
	set.AddressExclude, _ = filter.ParsePrefixes("1.1.1.1")
	set.InterfaceExclude, _ = filter.ParseRegexp("^eth0$")
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: set})
	r.Update(snapshot(1000), resolve)

	expect(t, scrape(r), []string{
		// cache's listener and both ends of api to cache; api to 1.1.1.1;
		// nginx's connection on the excluded eth0 address; DNS twice.
		`arcflow_exporter_filtered_total{collector="tcp",` + common + `} 7`,
		`arcflow_exporter_filtered_total{collector="addresses",` + common + `} 1`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="host",network="lab",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 1`,
	}, []string{"compose/shop/cache", "10.0.0.5", `port="443"`})

	r.SetTriggers([]workload.Trigger{{Workload: "systemd/h1/backup.service", Timer: "backup.timer"}, {Workload: "systemd/h1/cache", Timer: "cache.timer"}})
	expect(t, scrape(r), []string{
		`arcflow_workload_trigger{host="h1",kind="timer",name="backup.timer",network="lab",workload="systemd/h1/backup.service"} 1`,
	}, []string{"cache.timer"})

	r.SetRunning([]string{"systemd/h1/getty@tty1.service", "systemd/h1/cache"})
	expect(t, scrape(r), []string{
		`arcflow_workload_running{host="h1",network="lab",workload="systemd/h1/getty@tty1.service"} 1`,
	}, []string{`arcflow_workload_running{host="h1",network="lab",workload="systemd/h1/cache"}`})
}

// A host with a vpn.service, a vpn container whose namespace an app
// container joins, and api dialing app. vpn's sockets appear from the second
// sample.
func netnsSnapshot(vpnUp bool) collect.Snapshot {
	host := collect.Namespace{Inode: 1, Host: true,
		Addrs:   []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("10.0.0.5")}},
		Sockets: []collect.Socket{{State: collect.StateListen, Local: ap("0.0.0.0:22"), Inode: 10}},
	}
	shared := collect.Namespace{Inode: 2,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.5")}},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("0.0.0.0:8080"), Inode: 20},
			{Cookie: 1, State: collect.StateEstablished, Local: ap("172.18.0.5:8080"), Remote: ap("172.18.0.3:40000"), Inode: 21},
			{Cookie: 2, State: collect.StateEstablished, Local: ap("172.18.0.5:41000"), Remote: ap("10.8.0.9:443"), Inode: 22},
		},
		UDP:   []collect.Socket{{State: collect.StateClose, Local: ap("0.0.0.0:1194"), Inode: 70}},
		Flows: []collect.Flow{{OrigSrc: ap("10.0.0.9:50000"), OrigDst: ap("172.18.0.5:1194"), ReplySrc: ap("172.18.0.5:1194"), BytesOrig: 10}},
	}
	api := collect.Namespace{Inode: 3,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.3")}},
		Sockets: []collect.Socket{
			{Cookie: 3, State: collect.StateEstablished, Local: ap("172.18.0.3:40000"), Remote: ap("172.18.0.5:8080"), Inode: 30, BytesSent: 10},
		},
	}
	owners := map[uint32]int{10: 100, 20: 710, 21: 710, 22: 710, 30: 300}
	if vpnUp {
		owners[70] = 700
	}
	return collect.Snapshot{Namespaces: []collect.Namespace{host, shared, api}, Owners: owners}
}

func TestNetnsExclude(t *testing.T) {
	var set filter.Set
	set.NetnsExclude, _ = filter.ParseRegexp("vpn")
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: set})
	resolve := func(pid int) (workload.Workload, error) {
		return map[int]workload.Workload{
			100: {Key: "systemd/h1/vpn.service", Kind: "systemd", Name: "vpn.service"},
			300: {Key: "compose/shop/api", Kind: "compose", Name: "api"},
			700: {Key: "compose/shop/vpn", Kind: "compose", Name: "vpn"},
			710: {Key: "compose/shop/app", Kind: "compose", Name: "app"},
		}[pid], nil
	}
	r.Update(netnsSnapshot(false), resolve)
	expect(t, scrape(r), []string{
		`arcflow_connections{direction="outbound",` + common + `,peer="compose/shop/app",peer_host="h1",port="8080",proto="tcp",workload="compose/shop/api"} 1`,
	}, nil)

	r.SetRunning([]string{"compose/shop/api", "compose/shop/app", "compose/shop/vpn"})
	r.Update(netnsSnapshot(true), resolve)
	expect(t, scrape(r), []string{
		`arcflow_workload_running{host="h1",network="lab",workload="compose/shop/api"} 1`,
		// The host namespace stays though its workload matches.
		`arcflow_listener{address="0.0.0.0",host="h1",netns="host",network="lab",port="22",proto="tcp",workload="systemd/h1/vpn.service"} 1`,
		`arcflow_workload_info{group="",host="h1",image="",kind="compose",name="api",network="lab",role="",workload="compose/shop/api"} 1`,
		// app's listener, its two connections, and api's connection to it.
		`arcflow_exporter_filtered_total{collector="tcp",` + common + `} 4`,
		// vpn's listener and its flow.
		`arcflow_exporter_filtered_total{collector="udp",` + common + `} 2`,
	}, []string{"compose/shop/app", "compose/shop/vpn", "172.18.0.5", "10.8.0.9", "arcflow_connection"})
}

// A host whose web container publishes 8080 -> 80 through a proxy process,
// and an api container that dials the bridge gateway on 8080.
func mappedSnapshot() collect.Snapshot {
	host := collect.Namespace{Inode: 1, Host: true,
		Addrs: []collect.Addr{{Interface: "br-1", IP: netip.MustParseAddr("172.18.0.1")}},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("0.0.0.0:8080"), Inode: 10},
			{Cookie: 1, State: collect.StateEstablished, Local: ap("172.18.0.1:8080"), Remote: ap("172.18.0.3:40000"), Inode: 11},
			{Cookie: 2, State: collect.StateEstablished, Local: ap("172.18.0.1:50000"), Remote: ap("172.18.0.4:80"), Inode: 12},
		},
	}
	web := collect.Namespace{Inode: 2,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.4")}},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("0.0.0.0:80"), Inode: 20},
			{Cookie: 3, State: collect.StateEstablished, Local: ap("172.18.0.4:80"), Remote: ap("172.18.0.1:50000"), Inode: 21},
		},
	}
	api := collect.Namespace{Inode: 3,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.3")}},
		Sockets: []collect.Socket{
			{Cookie: 4, State: collect.StateEstablished, Local: ap("172.18.0.3:40000"), Remote: ap("172.18.0.1:8080"), Inode: 30, BytesSent: 10, BytesReceived: 20},
		},
	}
	return collect.Snapshot{
		Namespaces: []collect.Namespace{host, web, api},
		Owners:     map[uint32]int{10: 500, 11: 500, 12: 500, 20: 600, 21: 600, 30: 300},
	}
}

func TestPortMapping(t *testing.T) {
	published := ports.FromDocker(ports.Docker{"80/tcp": {{HostIp: "0.0.0.0", HostPort: "8080"}}}, "compose/shop/web")
	resolve := func(pid int) (workload.Workload, error) {
		return map[int]workload.Workload{
			300: {Key: "compose/shop/api", Kind: "compose", Name: "api"},
			500: {Key: "process/h1/docker-proxy", Kind: "process", Name: "docker-proxy"},
			600: {Key: "compose/shop/web", Kind: "compose", Name: "web", Ports: published},
		}[pid], nil
	}
	r := New(Options{Host: "h1", Network: "lab", Version: "test"})
	r.Update(mappedSnapshot(), resolve)

	expect(t, scrape(r), []string{
		`arcflow_port_mapping{container_port="80",host="h1",host_address="0.0.0.0",host_port="8080",network="lab",proto="tcp",workload="compose/shop/web"} 1`,
		// The client dialed the host; its peer is the container behind it.
		`arcflow_connections{direction="outbound",` + common + `,peer="compose/shop/web",peer_host="h1",port="80",proto="tcp",workload="compose/shop/api"} 1`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="private",network="lab",port="80",proto="tcp",workload="compose/shop/web"} 1`,
	}, []string{"docker-proxy", `port="8080",proto`, `direction="inbound"`})
}

// api talks to three databases; each argument is the cumulative byte count
// it has sent to one.
func peersSnapshot(a, b, c uint64) collect.Snapshot {
	ns := collect.Namespace{Inode: 1, Host: true, Sockets: []collect.Socket{
		{Cookie: 1, State: collect.StateEstablished, Local: ap("10.0.0.9:40001"), Remote: ap("10.0.0.1:5432"), Inode: 1, BytesSent: a},
		{Cookie: 2, State: collect.StateEstablished, Local: ap("10.0.0.9:40002"), Remote: ap("10.0.0.2:5432"), Inode: 2, BytesSent: b},
		{Cookie: 3, State: collect.StateEstablished, Local: ap("10.0.0.9:40003"), Remote: ap("10.0.0.3:5432"), Inode: 3, BytesSent: c},
	}}
	return collect.Snapshot{Namespaces: []collect.Namespace{ns}, Owners: map[uint32]int{1: 300, 2: 300, 3: 300}}
}

func TestPeerCapHysteresis(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", MaxPeers: 2})
	kept := func(peer string) bool {
		return strings.Contains(scrape(r), `arcflow_connections{direction="outbound",`+common+`,peer="`+peer+`"`)
	}
	truncated := func() string { return valueOf(scrape(r), `arcflow_exporter_truncated_total{collector="tcp",`) }

	r.Update(peersSnapshot(1000, 500, 100), resolve)
	if !kept("10.0.0.1") || !kept("10.0.0.2") || kept("10.0.0.3") || truncated() != "1" {
		t.Fatalf("first sample: want .1 and .2 kept, one truncated\n%s", scrape(r))
	}
	// .3 now sends more than .2, but not 20% more: membership holds.
	r.Update(peersSnapshot(2000, 1000, 700), resolve)
	r.Update(peersSnapshot(3000, 1500, 1400), resolve)
	if !kept("10.0.0.2") || kept("10.0.0.3") {
		t.Fatalf("a slightly busier peer displaced a kept one\n%s", scrape(r))
	}
	// Far busier: .3 returns, .2 is dropped.
	r.Update(peersSnapshot(4000, 2000, 3400), resolve)
	if kept("10.0.0.2") || !kept("10.0.0.3") || truncated() != "2" {
		t.Fatalf("a much busier peer stayed dropped\n%s", scrape(r))
	}

	// A series cap too small for any connection drops them all.
	r = New(Options{Host: "h1", Network: "lab", Version: "test", MaxSeries: 1})
	r.Update(peersSnapshot(1000, 500, 100), resolve)
	if got := scrape(r); strings.Contains(got, "arcflow_connections{") || truncated() != "3" {
		t.Fatalf("series cap not applied\n%s", got)
	}
}

func TestStaleKeysExpire(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test"})
	now := time.Unix(0, 0)
	r.now = func() time.Time { return now }
	r.Update(peersSnapshot(1000, 500, 100), resolve)
	now = now.Add(30 * time.Minute)
	r.Update(collect.Snapshot{}, resolve)
	if !strings.Contains(scrape(r), `peer="10.0.0.1"`) {
		t.Fatal("key expired before an hour idle")
	}
	now = now.Add(time.Hour)
	r.Update(collect.Snapshot{}, resolve)
	if got := scrape(r); strings.Contains(got, "arcflow_connection") || strings.Contains(got, "arcflow_workload_info{") {
		t.Fatalf("idle keys did not expire\n%s", got)
	}
}

func TestChurnStaysBounded(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", MaxSeries: 50})
	for i := range 1000 {
		ns := collect.Namespace{Inode: 1, Host: true, Sockets: []collect.Socket{
			{Cookie: uint64(i + 1), State: collect.StateEstablished, Local: ap("10.0.0.9:40000"), Remote: netip.AddrPortFrom(netip.MustParseAddr("10.0.0.1"), uint16(1000+i)), Inode: 1, BytesSent: 9},
		}}
		r.Update(collect.Snapshot{Namespaces: []collect.Namespace{ns}, Owners: map[uint32]int{1: 300}}, resolve)
	}
	for name, n := range map[string]int{"conns": len(r.conns), "bytes": len(r.bytes), "active": len(r.active), "score": len(r.score)} {
		if n > r.opt.MaxSeries {
			t.Errorf("%s holds %d keys after one-sample connections, want at most %d", name, n, r.opt.MaxSeries)
		}
	}
}

func TestLastSampleTimestamp(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test"})
	r.now = func() time.Time { return time.Unix(1700000000, 500e6) }
	expect(t, scrape(r), []string{`arcflow_exporter_last_sample_timestamp_seconds{` + common + `} 0`}, nil)
	r.Update(collect.Snapshot{}, resolve)
	expect(t, scrape(r), []string{`arcflow_exporter_last_sample_timestamp_seconds{` + common + `} 1.7000000005e+09`}, nil)
}

func TestUnixPeers(t *testing.T) {
	host := collect.Namespace{Inode: 1, Host: true, Unix: []collect.UnixSocket{
		{Inode: 50, State: collect.StateListen, Name: "/var/run/docker.sock"},
		{Inode: 51, State: collect.StateEstablished, Name: "/var/run/docker.sock", Peer: 52},
		{Inode: 53, State: collect.StateEstablished, Peer: 54}, // a socketpair
		{Inode: 54, State: collect.StateEstablished, Peer: 53},
		{Inode: 55, State: collect.StateClose, Name: "@0001a"},
		{Inode: 56, State: collect.StateListen, Name: "@/containerd-shim/0123456789abcdef0123.sock"},
	}}
	api := collect.Namespace{Inode: 3, Unix: []collect.UnixSocket{
		{Inode: 52, State: collect.StateEstablished, Peer: 51},
	}}
	r := New(Options{Host: "h1", Network: "lab", Version: "test"})
	r.Update(collect.Snapshot{
		Namespaces: []collect.Namespace{host, api},
		Owners:     map[uint32]int{50: 400, 51: 400, 52: 300, 53: 400, 54: 400, 55: 400, 56: 400},
	}, resolve)

	got := scrape(r)
	expect(t, got, []string{
		`arcflow_unix_listener{` + common + `,path="/var/run/docker.sock",workload="process/h1/dockerd"} 1`,
		`arcflow_unix_connections{` + common + `,path="/var/run/docker.sock",peer="process/h1/dockerd",workload="compose/shop/api"} 1`,
	}, []string{"@", `path=""`})
	if n := strings.Count(got, "arcflow_unix_connections{"); n != 1 {
		t.Errorf("want only the dialing end reported, got %d series", n)
	}
}

func TestUDPFlows(t *testing.T) {
	flow := collect.Flow{OrigSrc: ap("172.18.0.3:45000"), OrigDst: ap("172.18.0.2:8125"), ReplySrc: ap("172.18.0.2:8125")}
	cache := collect.Namespace{Inode: 2,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.2")}},
		UDP:   []collect.Socket{{State: collect.StateClose, Local: ap("0.0.0.0:8125"), Inode: 20}},
		Flows: []collect.Flow{flow},
	}
	api := collect.Namespace{Inode: 3,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("172.18.0.3")}},
		UDP: []collect.Socket{
			{State: collect.StateEstablished, Local: ap("172.18.0.3:45000"), Remote: ap("172.18.0.2:8125"), Inode: 30},
			{State: collect.StateClose, Local: ap("0.0.0.0:51000"), Inode: 31}, // an idle ephemeral socket
		},
		Flows: []collect.Flow{flow},
	}
	r := New(Options{Host: "h1", Network: "lab", Version: "test"})
	r.Update(collect.Snapshot{Namespaces: []collect.Namespace{cache, api}, Owners: map[uint32]int{20: 200, 30: 300, 31: 300}}, resolve)

	expect(t, scrape(r), []string{
		`arcflow_listener{address="0.0.0.0",host="h1",netns="private",network="lab",port="8125",proto="udp",workload="compose/shop/cache"} 1`,
		`arcflow_connections{direction="outbound",` + common + `,peer="compose/shop/cache",peer_host="h1",port="8125",proto="udp",workload="compose/shop/api"} 1`,
		`arcflow_connections{direction="inbound",` + common + `,peer="compose/shop/api",peer_host="h1",port="8125",proto="udp",workload="compose/shop/cache"} 1`,
	}, []string{"51000", "arcflow_connection_bytes_total"}) // no conntrack accounting, no byte counters
}

func TestMissedSampleDoesNotDoubleCount(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped()})
	r.Update(snapshot(1000), resolve)
	missed := snapshot(1000)
	missed.Namespaces = slices.Delete(missed.Namespaces, 1, 2) // cache's namespace read failed
	missed.Namespaces[1].Sockets = append(missed.Namespaces[1].Sockets,
		collect.Socket{Cookie: 7, State: collect.StateEstablished, Local: ap("172.18.0.3:40003"), Remote: ap("172.18.0.2:6379"), Inode: 33})
	missed.Owners[33] = 300
	r.Update(missed, resolve)
	r.Update(snapshot(1500), resolve)

	expect(t, scrape(r), []string{
		`arcflow_connection_bytes_total{direction="outbound",flow="sent",` + common + `,peer="compose/shop/cache",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/api"} 1500`,
		`arcflow_connection_bytes_total{direction="inbound",flow="received",` + common + `,peer="compose/shop/api",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/cache"} 1500`,
	}, []string{`peer="172.18.0.2"`})
}

func TestAcceptedConnectionOutlivesListener(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped()})
	r.Update(snapshot(1000), resolve)
	closed := snapshot(1500)
	closed.Namespaces[1].Sockets = closed.Namespaces[1].Sockets[1:] // cache stopped listening
	r.Update(closed, resolve)

	expect(t, scrape(r), []string{
		`arcflow_connection_bytes_total{direction="inbound",flow="received",` + common + `,peer="compose/shop/api",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/cache"} 1500`,
	}, []string{`port="40000"`, `peer="172.18.0.3"`})
}

func TestUnresolvedInboundPeer(t *testing.T) {
	s := snapshot(1000)
	// api's end closed first, and a connection from the bridge gateway has
	// no socket behind it.
	s.Namespaces[2].Sockets = s.Namespaces[2].Sockets[1:]
	s.Namespaces[1].Sockets = append(s.Namespaces[1].Sockets,
		collect.Socket{Cookie: 6, State: collect.StateEstablished, Local: ap("172.18.0.2:6379"), Remote: ap("172.18.0.1:45000"), Inode: 22})
	s.Owners[22] = 200
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped()})
	r.Update(s, resolve)

	expect(t, scrape(r), []string{
		// The client's namespace belongs to api alone.
		`arcflow_connections{direction="inbound",` + common + `,peer="compose/shop/api",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/cache"} 1`,
	}, []string{`peer="172.18.0.3"`, `peer="172.18.0.1"`})
}

func TestMappingFilteredByPort(t *testing.T) {
	published := ports.FromDocker(ports.Docker{"80/tcp": {{HostIp: "0.0.0.0", HostPort: "8080"}}}, "compose/shop/web")
	resolve := func(pid int) (workload.Workload, error) {
		return map[int]workload.Workload{600: {Key: "compose/shop/web", Kind: "compose", Name: "web", Ports: published}}[pid], nil
	}
	p, _ := filter.ParsePorts("8080")
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: filter.Set{Ports: p}})
	r.Update(mappedSnapshot(), resolve)

	expect(t, scrape(r), nil, []string{"arcflow_port_mapping{", `port="8080"`})
}

func TestSeriesCapCoversListeners(t *testing.T) {
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped(), MaxSeries: 1})
	r.Update(snapshot(1000), resolve)
	got := scrape(r)
	expect(t, got, nil, []string{"arcflow_listener{", "arcflow_workload_info{"})
	if n := valueOf(got, `arcflow_exporter_truncated_total{collector="tcp",`); n == "0" || n == "" {
		t.Errorf("truncated listeners not counted, got %q", n)
	}
}

// nginx listening on 80 with a public client, api dialing a database, and
// spam processes, named to sort first, each listening on a port.
func spamSnapshot(spam int) collect.Snapshot {
	ns := collect.Namespace{Inode: 1, Host: true,
		Addrs: []collect.Addr{{Interface: "eth0", IP: netip.MustParseAddr("10.0.0.5")}},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("0.0.0.0:80"), Inode: 10},
			{Cookie: 1, State: collect.StateEstablished, Local: ap("10.0.0.5:80"), Remote: ap("8.8.4.4:51000"), Inode: 11, BytesSent: 9},
			{Cookie: 3, State: collect.StateEstablished, Local: ap("10.0.0.5:40000"), Remote: ap("10.0.0.2:5432"), Inode: 30, BytesSent: 9},
		},
	}
	owners := map[uint32]int{10: 100, 11: 100, 30: 300}
	for i := range spam {
		ns.Sockets = append(ns.Sockets, collect.Socket{State: collect.StateListen, Local: netip.AddrPortFrom(netip.IPv4Unspecified(), uint16(1000+i)), Inode: uint32(1000 + i)})
		owners[uint32(1000+i)] = 1000 + i
	}
	return collect.Snapshot{Namespaces: []collect.Namespace{ns}, Owners: owners}
}

func TestProcessesCannotEvictServices(t *testing.T) {
	resolve := func(pid int) (workload.Workload, error) {
		if pid >= 1000 {
			name := "a" + strconv.Itoa(pid)
			return workload.Workload{Key: "process/h1/" + name, Kind: "process", Name: name}, nil
		}
		return resolve(pid)
	}
	r := New(Options{Host: "h1", Network: "lab", Version: "test", MaxSeries: 40})
	services := []string{
		`arcflow_workload_info{group="",host="h1",image="",kind="systemd",name="nginx.service",network="lab",role="",workload="systemd/h1/nginx.service"} 1`,
		`arcflow_workload_info{group="shop",host="h1",image="",kind="compose",name="api",network="lab",role="",workload="compose/shop/api"} 1`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="host",network="lab",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 1`,
		`arcflow_connections{direction="inbound",` + common + `,peer="public",peer_host="",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 1`,
		`arcflow_connections{direction="outbound",` + common + `,peer="10.0.0.2",peer_host="",port="5432",proto="tcp",workload="compose/shop/api"} 1`,
	}
	r.Update(spamSnapshot(50), resolve)
	got := scrape(r)
	expect(t, got, services, nil)
	if !strings.Contains(got, "process/h1/a") {
		t.Errorf("room left over not used for processes\n%s", got)
	}

	// Over the cap, workloads gone for missedSamples are forgotten.
	for range missedSamples {
		r.Update(spamSnapshot(0), resolve)
	}
	expect(t, scrape(r), services, []string{"process/h1/a"})
	if len(r.workloads) != 2 {
		t.Errorf("want only the 2 present workloads kept, got %d", len(r.workloads))
	}
}

func TestLabelsAreValidUTF8(t *testing.T) {
	resolve := func(int) (workload.Workload, error) {
		return workload.Workload{Key: "process/h1/web\xff", Kind: "process", Name: "web\xff"}, nil
	}
	r := New(Options{Host: "h1", Network: "lab", Version: "test"})
	r.Update(collect.Snapshot{
		Namespaces: []collect.Namespace{{Inode: 1, Host: true, Sockets: []collect.Socket{{State: collect.StateListen, Local: ap("0.0.0.0:80"), Inode: 1}}}},
		Owners:     map[uint32]int{1: 100},
	}, resolve)
	got := scrape(r)
	if !utf8.ValidString(got) {
		t.Fatalf("invalid UTF-8 in output\n%q", got)
	}
	expect(t, got, nil, []string{"�"})
}

func TestImageFollowsRedeploy(t *testing.T) {
	image, started := "redis:7", time.Unix(100, 0)
	resolve := func(pid int) (workload.Workload, error) {
		w, err := resolve(pid)
		if pid == 200 {
			w.Image, w.Started = image, started
		}
		return w, err
	}
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: dnsPortDropped()})
	r.Update(snapshot(1000), resolve)
	image, started = "redis:8", time.Unix(200, 0)
	r.Update(snapshot(1000), resolve)

	expect(t, scrape(r), []string{
		`arcflow_workload_info{group="shop",host="h1",image="redis:8",kind="compose",name="cache",network="lab",role="",workload="compose/shop/cache"} 1`,
	}, []string{`image="redis:7"`})
}

// valueOf returns the value on the first line starting with prefix.
func valueOf(out, prefix string) string {
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(line[strings.LastIndexByte(line, ' '):])
		}
	}
	return ""
}

// A VPN gateway: HAProxy on the private address takes clients from the
// tunnel and the internet, and the host forwards tunnel clients to another
// host and to the internet.
func gatewaySnapshot() collect.Snapshot {
	host := collect.Namespace{Inode: 1, Host: true,
		Addrs: []collect.Addr{
			{Interface: "eth1", IP: netip.MustParseAddr("10.0.0.5"), Prefix: netip.MustParsePrefix("10.0.0.0/24")},
			{Interface: "tailscale0", IP: netip.MustParseAddr("100.100.0.1"), Prefix: netip.MustParsePrefix("100.100.0.0/16")},
		},
		Sockets: []collect.Socket{
			{State: collect.StateListen, Local: ap("10.0.0.5:443"), Inode: 10},
			{Cookie: 1, State: collect.StateEstablished, Local: ap("10.0.0.5:443"), Remote: ap("100.100.3.3:50000"), Inode: 11, BytesSent: 700},
			{Cookie: 2, State: collect.StateEstablished, Local: ap("10.0.0.5:443"), Remote: ap("100.100.4.4:50001"), Inode: 11, BytesSent: 300},
			{Cookie: 3, State: collect.StateEstablished, Local: ap("10.0.0.5:443"), Remote: ap("203.0.113.9:50002"), Inode: 11, BytesSent: 50},
		},
		Flows: []collect.Flow{
			// Tunnel client to another host's service, masqueraded.
			{Proto: collect.TCP, OrigSrc: ap("100.100.3.3:50010"), OrigDst: ap("10.0.0.21:443"), ReplySrc: ap("10.0.0.21:443"), BytesOrig: 40, BytesReply: 400},
			// Tunnel client out to the internet through the exit node.
			{Proto: collect.TCP, OrigSrc: ap("100.100.3.3:50011"), OrigDst: ap("198.51.100.7:443"), ReplySrc: ap("198.51.100.7:443"), BytesOrig: 9, BytesReply: 9},
			// One tunnel client to another.
			{Proto: collect.TCP, OrigSrc: ap("100.100.3.3:50013"), OrigDst: ap("100.100.4.4:22"), ReplySrc: ap("100.100.4.4:22"), BytesOrig: 9, BytesReply: 9},
			// Something unfolded routed between two other hosts.
			{Proto: collect.UDP, OrigSrc: ap("10.0.0.30:50012"), OrigDst: ap("10.0.0.21:53"), ReplySrc: ap("10.0.0.21:53"), BytesOrig: 9, BytesReply: 9},
		},
	}
	return collect.Snapshot{Namespaces: []collect.Namespace{host}, Owners: map[uint32]int{10: 100, 11: 100}}
}

func TestFoldClients(t *testing.T) {
	vpn, err := filter.ParseFold("vpn-clients=interface:tailscale0")
	if err != nil {
		t.Fatal(err)
	}
	inc, _ := filter.ParsePrefixes("10.0.0.0/8")
	r := New(Options{Host: "h1", Network: "lab", Version: "test", Filter: filter.Set{AddressInclude: inc}, Folds: []filter.Fold{vpn}})
	r.Update(gatewaySnapshot(), resolve)
	r.Update(gatewaySnapshot(), resolve)
	expect(t, scrape(r), []string{
		// Both tunnel clients fold into one peer, which the address filter
		// does not drop, since it publishes no address.
		`arcflow_connections{direction="inbound",` + common + `,peer="clients/vpn-clients",peer_host="",port="443",proto="tcp",workload="systemd/h1/nginx.service"} 2`,
		`arcflow_connection_bytes_total{direction="inbound",flow="sent",` + common + `,peer="clients/vpn-clients",peer_host="",port="443",proto="tcp",workload="systemd/h1/nginx.service"} 1000`,
		// The forwarded flow is published from the group to its destination.
		`arcflow_connection_bytes_total{direction="forwarded",flow="received",` + common + `,peer="10.0.0.21",peer_host="",port="443",proto="tcp",workload="clients/vpn-clients"} 400`,
	}, []string{`100.100.`, `198.51.100.7`, `peer="public"`, `port="53"`, `workload=""`})

	// A rule limited to a port folds only clients reaching it.
	web, _ := filter.ParseFold("internet-clients=0.0.0.0/0,port:8443")
	r = New(Options{Host: "h1", Network: "lab", Version: "test", Folds: []filter.Fold{web}})
	r.Update(gatewaySnapshot(), resolve)
	expect(t, scrape(r), []string{
		`arcflow_connections{direction="inbound",` + common + `,peer="public",peer_host="",port="443",proto="tcp",workload="systemd/h1/nginx.service"} 1`,
	}, []string{`clients/`, `direction="forwarded"`})

	// Without an address filter, a flow from one client to another still
	// publishes neither address.
	r = New(Options{Host: "h1", Network: "lab", Version: "test", Folds: []filter.Fold{vpn}})
	r.Update(gatewaySnapshot(), resolve)
	r.Update(gatewaySnapshot(), resolve)
	expect(t, scrape(r), []string{
		`arcflow_connection_bytes_total{direction="forwarded",flow="received",` + common + `,peer="10.0.0.21",peer_host="",port="443",proto="tcp",workload="clients/vpn-clients"} 400`,
	}, []string{`peer="100.100.`, `port="22"`})
}

func TestParseFold(t *testing.T) {
	f, err := filter.ParseFold("vpn-clients=100.64.0.0/10,interface:tailscale0,port:443,port:8000-8100")
	if err != nil || f.Name != "vpn-clients" || len(f.Sources) != 1 || f.Interfaces[0] != "tailscale0" || len(f.Ports) != 2 {
		t.Fatalf("got %+v, %v", f, err)
	}
	for _, bad := range []string{"vpn-clients", "VPN=10.0.0.0/8", "vpn=port:443", "vpn=not-a-cidr"} {
		if _, err := filter.ParseFold(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}
