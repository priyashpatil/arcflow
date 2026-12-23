// Command sim plays a lab scenario as a fleet of arcflow-exporters: one
// /metrics endpoint per simulated host, plus HTTP service discovery so the
// metrics database scrapes them like real targets. See docs/architecture/lab.md.
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"
)

func main() {
	scenario := flag.String("scenario", "lab/scenarios/three-hosts.yaml", "scenario file")
	listen := flag.String("listen", ":9100", "address to serve on")
	advertise := flag.String("advertise", "sim:9100", "address the metrics database reaches the simulator at")
	window := flag.Duration("backfill", 0, "write this much past data into -vm, then exit, instead of serving")
	vm := flag.String("vm", "http://victoriametrics:8428", "VictoriaMetrics URL for -backfill")
	step := flag.Duration("step", 15*time.Second, "scrape interval to backfill at")
	flag.Parse()

	sc, err := loadScenario(*scenario)
	if err != nil {
		slog.Error("Cannot load the scenario", "err", err)
		os.Exit(1)
	}
	if *window > 0 {
		if err := backfill(sc, *vm, *window, *step); err != nil {
			slog.Error("Backfill failed", "err", err)
			os.Exit(1)
		}
		return
	}
	s := newSim(sc, *advertise)
	go s.run(make(chan struct{}))

	slog.Info("Simulating", "scenario", *scenario, "network", sc.Network,
		"hosts", len(sc.Hosts), "devices", len(sc.Devices), "connections", len(sc.Connections), "listen", *listen)
	if err := http.ListenAndServe(*listen, s.handler()); err != nil {
		slog.Error("Server stopped", "err", err)
		os.Exit(1)
	}
}
