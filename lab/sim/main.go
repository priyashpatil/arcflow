// Command sim plays a lab scenario as a fleet of arcflow-exporters: one
// /metrics endpoint per simulated host, plus HTTP service discovery so the
// metrics database scrapes them like real targets. See docs/architecture/lab.md.
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
)

func main() {
	scenario := flag.String("scenario", "lab/scenarios/three-hosts.yaml", "scenario file")
	listen := flag.String("listen", ":9100", "address to serve on")
	advertise := flag.String("advertise", "sim:9100", "address the metrics database reaches the simulator at")
	flag.Parse()

	sc, err := loadScenario(*scenario)
	if err != nil {
		slog.Error("Cannot load the scenario", "err", err)
		os.Exit(1)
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
