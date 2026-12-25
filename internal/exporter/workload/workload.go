// Package workload names the workload a process belongs to: its Compose
// service or container through the Docker API, else its systemd unit, else
// its executable. Keys follow docs/spec/metrics-contract.md.
package workload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

const (
	retryAfter  = 30 * time.Second // a failed container lookup is not retried sooner
	recheckEach = time.Minute      // how often a missing Docker socket is looked for again
)

// Resolver maps PIDs to workloads. It is not safe for concurrent use.
type Resolver struct {
	host     string
	procRoot string
	socket   string
	docker   *http.Client // nil while the Docker socket is missing
	checked  time.Time
	cache    map[string]Workload  // container ID -> workload; zero when Docker does not know it
	failed   map[string]time.Time // container ID -> last failed lookup
	used     map[string]bool
}

// New returns a resolver for host. dockerSocket may be empty.
func New(host, procRoot, dockerSocket string) *Resolver {
	r := &Resolver{host: host, procRoot: procRoot, socket: dockerSocket,
		cache: map[string]Workload{}, failed: map[string]time.Time{}, used: map[string]bool{}}
	r.checkDocker()
	return r
}

// checkDocker connects to the Docker socket when it exists.
func (r *Resolver) checkDocker() {
	r.checked = time.Now()
	if _, err := os.Stat(r.socket); err != nil {
		r.docker = nil
		return
	}
	if r.docker == nil {
		r.docker = &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", r.socket)
			}},
		}
	}
}

// errNotDocker is a container ID Docker does not know, such as podman's or
// containerd's.
var errNotDocker = errors.New("inspect container: not a Docker container")

// Resolve names pid's workload. A failed container lookup returns only the
// error, so the container is not misnamed as a process.
func (r *Resolver) Resolve(pid int) (Workload, error) {
	dir := filepath.Join(r.procRoot, strconv.Itoa(pid))
	cgroup, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
	paths := cgroupPaths(string(cgroup))

	if id := containerID.FindString(strings.Join(paths, "\n")); id != "" && r.docker != nil {
		if w, err := r.container(id); !errors.Is(err, errNotDocker) {
			return w, err
		}
	}
	if unit := systemdUnit(paths); unit != "" {
		return Workload{Key: "systemd/" + r.host + "/" + unit, Kind: contract.KindSystemd, Name: unit}, nil
	}
	comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
	name := strings.TrimSpace(string(comm))
	return Workload{Key: "process/" + r.host + "/" + name, Kind: contract.KindProcess, Name: name}, nil
}

// Running lists the systemd units and containers that have a process on
// this host, sockets or not, by resolving every PID under the proc root.
// Plain processes are left out: anyone can name one.
func (r *Resolver) Running() []string {
	entries, _ := os.ReadDir(r.procRoot)
	seen := map[string]bool{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if w, err := r.Resolve(pid); err == nil && w.Kind != contract.KindProcess {
			seen[w.Key] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// Sweep forgets containers not resolved since the previous Sweep and
// failures old enough to retry, and looks for the Docker socket again.
func (r *Resolver) Sweep() {
	for id := range r.cache {
		if !r.used[id] {
			delete(r.cache, id)
		}
	}
	clear(r.used)
	for id, t := range r.failed {
		if time.Since(t) >= retryAfter {
			delete(r.failed, id)
		}
	}
	if time.Since(r.checked) >= recheckEach {
		r.checkDocker()
	}
}

func (r *Resolver) container(id string) (Workload, error) {
	r.used[id] = true
	if w, ok := r.cache[id]; ok {
		if w.Key == "" {
			return w, errNotDocker
		}
		return w, nil
	}
	if _, ok := r.failed[id]; ok {
		return Workload{}, fmt.Errorf("inspect container: failed within %s", retryAfter)
	}
	w, err := r.inspect(id)
	if errors.Is(err, errNotDocker) {
		r.cache[id] = Workload{}
		return w, err
	}
	if err != nil {
		r.failed[id] = time.Now()
		return Workload{}, err
	}
	r.cache[id] = w
	return w, nil
}

func (r *Resolver) inspect(id string) (Workload, error) {
	resp, err := r.docker.Get("http://docker/containers/" + id + "/json")
	if err != nil {
		return Workload{}, fmt.Errorf("inspect container: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Workload{}, errNotDocker
	}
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&c); err != nil {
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
	return w, nil
}

// userService is a user's service manager, whose cgroup subtree systemd
// delegates to that user.
var userService = regexp.MustCompile(`/user@[0-9]+\.service(/|$)`)

// cgroupPaths returns the paths in a /proc/<pid>/cgroup file, each cut
// after its first user@<uid>.service component, below which the user names
// the cgroups.
func cgroupPaths(cgroup string) []string {
	var paths []string
	for line := range strings.Lines(cgroup) {
		path := strings.TrimSpace(line[strings.LastIndexByte(line, ':')+1:])
		if m := userService.FindStringIndex(path); m != nil {
			path = strings.TrimSuffix(path[:m[1]], "/")
		}
		paths = append(paths, path)
	}
	return paths
}

// systemdUnit returns the service unit among cgroup paths, if any.
func systemdUnit(paths []string) string {
	for _, path := range paths {
		if unit := filepath.Base(path); strings.HasSuffix(unit, ".service") {
			return unit
		}
	}
	return ""
}
