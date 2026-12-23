package registry

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/priyashpatil/arcflow/internal/exporter/collect"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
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
			{Interface: "eth0", IP: netip.MustParseAddr("10.0.0.5")},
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

func TestUpdateClassifiesAndAccumulates(t *testing.T) {
	ports, _ := filter.ParsePorts("53")
	r := New(Options{Host: "h1", Network: "lab", Version: "test", ExcludePorts: ports})
	r.Update(snapshot(1000), resolve)
	r.Update(snapshot(1500), resolve) // same sockets, 500 more bytes

	var out strings.Builder
	r.WriteTo(&out)
	got := out.String()
	const common = `host="h1",network="lab"`
	for _, want := range []string{
		// Container to container resolves to the listener's workload, both ways.
		`arcflow_connection_bytes_total{direction="outbound",flow="sent",` + common + `,peer="compose/shop/cache",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/api"} 1500`,
		`arcflow_connection_bytes_total{direction="inbound",flow="received",` + common + `,peer="compose/shop/api",peer_host="h1",port="6379",proto="tcp",workload="compose/shop/cache"} 1500`,
		// Public peers collapse in both directions.
		`arcflow_connections{direction="outbound",` + common + `,peer="public",peer_host="",port="443",proto="tcp",workload="compose/shop/api"} 1`,
		`arcflow_connection_bytes_total{direction="inbound",flow="sent",` + common + `,peer="public",peer_host="",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 900`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="host",network="lab",port="80",proto="tcp",workload="systemd/h1/nginx.service"} 1`,
		`arcflow_listener{address="0.0.0.0",host="h1",netns="private",network="lab",port="6379",proto="tcp",workload="compose/shop/cache"} 1`,
		`arcflow_host_address{address="172.18.0.1",host="h1",interface="br-1",network="lab",scope="host"} 1`,
		`arcflow_host_address{address="10.0.0.5",host="h1",interface="eth0",network="lab",scope="network"} 1`,
		// DNS, Docker's resolver included, is dropped and counted.
		`arcflow_exporter_filtered_total{collector="tcp",` + common + `} 4`,
	} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(got, `port="53"`) || strings.Contains(got, "dockerd") {
		t.Error("DNS was published")
	}
	if t.Failed() {
		t.Log(got)
	}
}
