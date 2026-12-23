//go:build linux

// Command arcflow-exporter publishes what this host listens on and connects
// to as contract v1alpha1 metrics. See docs/architecture/exporter.md.
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/priyashpatil/arcflow/internal/exporter/collect"
	"github.com/priyashpatil/arcflow/internal/exporter/filter"
	"github.com/priyashpatil/arcflow/internal/exporter/registry"
	"github.com/priyashpatil/arcflow/internal/exporter/workload"
)

var version = "dev" // set with -ldflags "-X main.version=..."

func main() {
	hostname, _ := os.Hostname()
	var (
		listen      = flag.String("web.listen-address", ":9810", "address to serve /metrics on")
		host        = flag.String("host", hostname, "the host label")
		network     = flag.String("network", "default", "the network label")
		procRoot    = flag.String("path.procfs", "/proc", "procfs mount point")
		docker      = flag.String("docker.socket", "/var/run/docker.sock", "Docker API socket; empty disables container names")
		interval    = flag.Duration("sample.interval", 5*time.Second, "how often to read sockets")
		publicPeers = flag.Bool("peer.public-addresses", false, "keep outbound public addresses instead of collapsing them to public")
		portExclude = flag.String("filter.port-exclude", "53", "listening ports or ranges to drop, comma-separated")
	)
	flag.Parse()

	ports, err := filter.ParsePorts(*portExclude)
	if err != nil {
		slog.Error("Invalid --filter.port-exclude", "err", err)
		os.Exit(2)
	}
	if _, err := os.Stat(*docker); *docker != "" && err != nil {
		slog.Warn("Docker socket unavailable; containers are named as processes", "socket", *docker, "err", err)
		*docker = ""
	}

	reg := registry.New(registry.Options{
		Host: *host, Network: *network, Version: version,
		PublicPeers: *publicPeers, ExcludePorts: ports,
	})
	res := workload.New(*host, *procRoot, *docker)
	sample := func() {
		snap, err := collect.Sample(*procRoot, func(err error) {
			reg.Error("tcp")
			slog.Debug("Namespace skipped", "err", err)
		})
		if err != nil {
			reg.Error("tcp")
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
	if err := http.ListenAndServe(*listen, nil); err != nil {
		slog.Error("Server stopped", "err", err)
		os.Exit(1)
	}
}
