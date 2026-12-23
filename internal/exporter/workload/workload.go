// Package workload names the workload a process belongs to: its Compose
// service or container through the Docker API, else its systemd unit, else
// its executable. Keys follow docs/spec/metrics-contract.md.
package workload

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/priyashpatil/arcflow/internal/exporter/ports"
	"github.com/priyashpatil/arcflow/pkg/contract"
)

// Workload is one named workload instance.
type Workload struct {
	Key, Kind, Group, Role, Name, Image string
	Started                             time.Time // orders instances; zero when unknown
	Ports                               []ports.Mapping
}

var containerID = regexp.MustCompile(`[0-9a-f]{64}`)

// Resolver maps PIDs to workloads. It is not safe for concurrent use.
type Resolver struct {
	host     string
	procRoot string
	docker   *http.Client // nil without a Docker socket
	cache    map[string]Workload
	used     map[string]bool
}

// New returns a resolver for host. dockerSocket may be empty.
func New(host, procRoot, dockerSocket string) *Resolver {
	r := &Resolver{host: host, procRoot: procRoot, cache: map[string]Workload{}, used: map[string]bool{}}
	if dockerSocket != "" {
		r.docker = &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", dockerSocket)
			}},
		}
	}
	return r
}

// Resolve names pid's workload. A failed container lookup falls back to the
// process and is returned as an error alongside it.
func (r *Resolver) Resolve(pid int) (Workload, error) {
	dir := filepath.Join(r.procRoot, strconv.Itoa(pid))
	cgroup, _ := os.ReadFile(filepath.Join(dir, "cgroup"))

	var err error
	if id := containerID.Find(cgroup); id != nil && r.docker != nil {
		var w Workload
		if w, err = r.container(string(id)); err == nil {
			return w, nil
		}
	}
	if unit := systemdUnit(string(cgroup)); unit != "" {
		return Workload{Key: "systemd/" + r.host + "/" + unit, Kind: contract.KindSystemd, Name: unit}, err
	}
	comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
	name := strings.TrimSpace(string(comm))
	return Workload{Key: "process/" + r.host + "/" + name, Kind: contract.KindProcess, Name: name}, err
}

// Sweep forgets containers not resolved since the previous Sweep.
func (r *Resolver) Sweep() {
	for id := range r.cache {
		if !r.used[id] {
			delete(r.cache, id)
		}
	}
	clear(r.used)
}

func (r *Resolver) container(id string) (Workload, error) {
	r.used[id] = true
	if w, ok := r.cache[id]; ok {
		return w, nil
	}
	resp, err := r.docker.Get("http://docker/containers/" + id + "/json")
	if err != nil {
		return Workload{}, fmt.Errorf("inspect container: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Workload{}, fmt.Errorf("inspect container: %s", resp.Status)
	}
	var c struct {
		Name   string
		Config struct {
			Image  string
			Labels map[string]string
		}
		State           struct{ StartedAt time.Time }
		NetworkSettings struct{ Ports ports.Docker }
	}
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return Workload{}, fmt.Errorf("decode container: %w", err)
	}

	l := c.Config.Labels
	w := Workload{
		Group:   l["app.kubernetes.io/part-of"],
		Role:    l["app.kubernetes.io/component"],
		Image:   c.Config.Image,
		Started: c.State.StartedAt,
	}
	if project, service := l["com.docker.compose.project"], l["com.docker.compose.service"]; project != "" && service != "" {
		w.Key, w.Kind, w.Name = "compose/"+project+"/"+service, contract.KindCompose, service
		if w.Group == "" {
			w.Group = project
		}
	} else {
		name := strings.TrimPrefix(c.Name, "/")
		w.Key, w.Kind, w.Name = "container/"+r.host+"/"+name, contract.KindContainer, name
	}
	w.Ports = ports.FromDocker(c.NetworkSettings.Ports, w.Key)
	r.cache[id] = w
	return w, nil
}

// systemdUnit returns the service unit in a /proc/<pid>/cgroup file, if any.
func systemdUnit(cgroup string) string {
	for line := range strings.Lines(cgroup) {
		path := strings.TrimSpace(line[strings.LastIndexByte(line, ':')+1:])
		if unit := filepath.Base(path); strings.HasSuffix(unit, ".service") {
			return unit
		}
	}
	return ""
}
