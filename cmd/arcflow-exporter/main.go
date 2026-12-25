//go:build linux

// Command arcflow-exporter publishes what this host listens on and connects
// to as contract v1alpha1 metrics. See docs/architecture/exporter.md.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/priyashpatil/arcflow/internal/exporter/collect"
	"github.com/priyashpatil/arcflow/internal/exporter/dns"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
	"github.com/priyashpatil/arcflow/internal/exporter/registry"
	"github.com/priyashpatil/arcflow/internal/exporter/workload"
	"github.com/prometheus/exporter-toolkit/web"
	"golang.org/x/sys/unix"
)

var version = "dev" // set with -ldflags "-X main.version=..."

func main() {
	hostname, _ := os.Hostname()
	var (
		listen      = flag.String("web.listen-address", ":9810", "address to serve /metrics on")
		webConfig   = flag.String("web.config.file", "", "TLS and basic auth configuration file, in the Prometheus exporter web config format")
		host        = flag.String("host", hostname, "the host label")
		network     = flag.String("network", "default", "the network label")
		procRoot    = flag.String("path.procfs", "/proc", "procfs mount point")
		rootfs      = flag.String("path.rootfs", "", "the host's root directory, read for enabled systemd timers; empty is the root of PID 1 under --path.procfs")
		docker      = flag.String("docker.socket", "/var/run/docker.sock", "Docker API socket; empty disables container names")
		interval    = flag.Duration("sample.interval", 5*time.Second, "how often to read sockets")
		publicPeers = flag.Bool("peer.public-addresses", false, "keep outbound public addresses instead of collapsing them to public")
		publicNets  = flag.Bool("peer.public-prefixes", false, "keep outbound public addresses as their /24 (IPv4) or /48 (IPv6) network instead of collapsing them to public; wins over --peer.public-addresses; needs server v0.1.19 or later")
		portExclude = flag.String("filter.port-exclude", "53", "listening ports or ranges to drop, comma-separated")
		addrInclude = flag.String("filter.address-include", "", "CIDRs to publish, local and peer addresses; empty is all")
		addrExclude = flag.String("filter.address-exclude", "", "CIDRs to drop, local and peer addresses")
		ifInclude   = flag.String("filter.interface-include", "", "regexp of host interfaces whose addresses to publish; empty is all")
		ifExclude   = flag.String("filter.interface-exclude", "", "regexp of host interfaces whose addresses to drop")
		wlInclude   = flag.String("filter.workload-include", "", "regexp of workload keys to publish; empty is all")
		wlExclude   = flag.String("filter.workload-exclude", "", "regexp of workload keys to drop")
		netnsExcl   = flag.String("filter.netns-exclude", "", "regexp of workload keys whose private network namespace to drop, with every workload in it")
		maxSeries   = flag.Int("limit.series", 2000, "most series to publish")
		maxPeers    = flag.Int("limit.peers-per-workload", 100, "most peers to publish per workload")
		dnsSocket   = flag.String("collector.dns.socket", dns.DefaultSocket, "systemd-resolved Monitor varlink socket, or a relay to it")
		collectors  collect.Collectors
	)
	flag.BoolVar(&collectors.TCP, "collector.tcp", true, "collect TCP sockets; --no-collector.tcp disables")
	flag.BoolVar(&collectors.UDP, "collector.udp", true, "collect UDP sockets; --no-collector.udp disables")
	flag.BoolVar(&collectors.Unix, "collector.unix", true, "collect Unix sockets; --no-collector.unix disables")
	flag.BoolVar(&collectors.Conntrack, "collector.conntrack", true, "collect UDP flows from conntrack; --no-collector.conntrack disables")
	dnsNames := flag.Bool("collector.dns", false, "name outbound public peers by the domains the host resolved them from, through systemd-resolved; needs server v0.1.22 or later")
	var folds []filter.Fold
	flag.Func("peer.fold", "publish inbound clients as one named group instead of by address, and the flows this host forwards from them: <name>=<cidr|interface:NAME|port:PORT>,..., such as vpn-clients=100.64.0.0/10,interface:tailscale0; repeatable, the first match wins; needs server v0.1.32 or later",
		func(s string) error {
			f, err := filter.ParseFold(s)
			folds = append(folds, f)
			return err
		})
	flag.CommandLine.Parse(negatedFlags(os.Args[1:]))

	var set filter.Set
	for _, err := range []error{
		parse(&set.Ports, filter.ParsePorts, *portExclude),
		parse(&set.AddressInclude, filter.ParsePrefixes, *addrInclude),
		parse(&set.AddressExclude, filter.ParsePrefixes, *addrExclude),
		parse(&set.InterfaceInclude, filter.ParseRegexp, *ifInclude),
		parse(&set.InterfaceExclude, filter.ParseRegexp, *ifExclude),
		parse(&set.WorkloadInclude, filter.ParseRegexp, *wlInclude),
		parse(&set.WorkloadExclude, filter.ParseRegexp, *wlExclude),
		parse(&set.NetnsExclude, filter.ParseRegexp, *netnsExcl),
	} {
		if err != nil {
			slog.Error("Invalid filter flag", "err", err)
			os.Exit(2)
		}
	}
	// Forwarded TCP flows matter only to fold rules.
	collectors.ForwardedTCP = len(folds) > 0
	if acct, err := os.ReadFile(filepath.Join(*procRoot, "sys/net/netfilter/nf_conntrack_acct")); collectors.Conntrack && err == nil && strings.TrimSpace(string(acct)) == "0" {
		slog.Warn("Conntrack accounting is off, so UDP and forwarded flows count no bytes; set net.netfilter.nf_conntrack_acct=1")
	}
	missing := missingCaps()
	collectors.OwnNamespaceOnly = slices.Contains(missing, "CAP_SYS_ADMIN")
	if len(missing) > 0 {
		slog.Warn("Missing capabilities; some namespaces, socket owners, or UDP flows are missed",
			"missing", strings.Join(missing, ","), "own_namespace_only", collectors.OwnNamespaceOnly)
	}
	if *webConfig == "" && wildcard(*listen) {
		slog.Warn("Serving metrics over plain HTTP without a password on every interface; set --web.listen-address to a private address, or --web.config.file",
			"address", *listen)
	}
	if _, err := os.Stat(*docker); *docker != "" && err != nil {
		slog.Warn("Docker socket unavailable; containers are named as processes until it appears", "socket", *docker, "err", err)
	}

	opt := registry.Options{
		Host: *host, Network: *network, Version: version,
		PublicPeers: *publicPeers, PublicPrefixes: *publicNets, Filter: set,
		MaxSeries: *maxSeries, MaxPeers: *maxPeers,
		EphemeralLow: ephemeralLow(*procRoot), Folds: folds,
	}
	if *dnsNames {
		names := dns.NewCache(4096, time.Hour)
		go dns.Watch(context.Background(), *dnsSocket, names, slog.Default())
		opt.Names = names
	}
	reg := registry.New(opt)
	res := workload.New(*host, *procRoot, *docker)
	if *rootfs == "" {
		*rootfs = filepath.Join(*procRoot, "1/root")
	}
	var unitsRead time.Time
	sample := func() {
		if time.Since(unitsRead) >= time.Minute {
			reg.SetTriggers(workload.Timers(*rootfs, *host))
			reg.SetRunning(res.Running())
			unitsRead = time.Now()
		}
		snap, err := collect.Sample(*procRoot, collectors, func(collector string, err error) {
			reg.Error(collector)
			slog.Debug("Collector failed in a namespace", "collector", collector, "err", err)
		})
		if err != nil {
			reg.Error(collect.TCP)
			slog.Error("Sample failed", "err", err)
			return
		}
		reg.Update(snap, res.Resolve)
		res.Sweep()
	}
	sample()
	go func() {
		for range time.Tick(*interval) {
			sample()
		}
	}()

	http.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		reg.WriteTo(w)
	})
	slog.Info("Serving metrics", "address", *listen, "host", *host, "network", *network, "version", version)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	addrs := []string{*listen}
	if err := web.ListenAndServe(srv, &web.FlagConfig{WebListenAddresses: &addrs, WebConfigFile: webConfig}, slog.Default()); err != nil {
		slog.Error("Server stopped", "err", err)
		os.Exit(1)
	}
}

// wildcard reports whether addr listens on every interface.
func wildcard(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return host == "" || (err == nil && ip.IsUnspecified())
}

// ephemeralLow reads the start of the ephemeral port range, or returns zero
// for the registry's default.
func ephemeralLow(procRoot string) uint16 {
	b, _ := os.ReadFile(filepath.Join(procRoot, "sys/net/ipv4/ip_local_port_range"))
	low, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\t")
	n, _ := strconv.ParseUint(low, 10, 16)
	return uint16(n)
}

// missingCaps names the capabilities the collectors need that this process
// lacks: entering namespaces, reading other processes' sockets and fds, and
// dumping conntrack.
func missingCaps() []string {
	status, _ := os.ReadFile("/proc/self/status")
	var eff uint64
	for line := range strings.Lines(string(status)) {
		if hex, ok := strings.CutPrefix(line, "CapEff:"); ok {
			eff, _ = strconv.ParseUint(strings.TrimSpace(hex), 16, 64)
		}
	}
	var missing []string
	for _, c := range []struct {
		bit  int
		name string
	}{{unix.CAP_SYS_ADMIN, "CAP_SYS_ADMIN"}, {unix.CAP_SYS_PTRACE, "CAP_SYS_PTRACE"},
		{unix.CAP_DAC_READ_SEARCH, "CAP_DAC_READ_SEARCH"}, {unix.CAP_NET_ADMIN, "CAP_NET_ADMIN"}} {
		if eff&(1<<c.bit) == 0 {
			missing = append(missing, c.name)
		}
	}
	return missing
}

func parse[T any](dst *T, parse func(string) (T, error), s string) (err error) {
	*dst, err = parse(s)
	return err
}

// negatedFlags rewrites --no-collector.<name> as --collector.<name>=false,
// in the style of node_exporter.
func negatedFlags(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		name := strings.TrimLeft(a, "-")
		if strings.HasPrefix(a, "-") && strings.HasPrefix(name, "no-collector.") {
			a = "--" + strings.TrimPrefix(name, "no-") + "=false"
		}
		out[i] = a
	}
	return out
}
