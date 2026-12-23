package workload

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDocker serves status for every request on a Unix socket and counts
// the requests.
func fakeDocker(t *testing.T, status int) (socket string, requests *int) {
	t.Helper()
	dir, err := os.MkdirTemp("", "docker")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	requests = new(int)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*requests++
		w.WriteHeader(status)
	}))
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return socket, requests
}

// fakeProc writes a /proc/<pid> with a container ID in its cgroup.
func fakeProc(t *testing.T, pid, cgroup, comm string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup), 0o644)
	os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644)
	return root
}

var podmanCgroup = "0::/machine.slice/libpod-" + strings.Repeat("ab", 32) + ".scope/container\n"

func TestUnknownContainerFallsBack(t *testing.T) {
	socket, requests := fakeDocker(t, http.StatusNotFound)
	r := New("h1", fakeProc(t, "42", podmanCgroup, "postgres"), socket)

	for range 2 {
		w, err := r.Resolve(42)
		if err != nil {
			t.Fatalf("a container Docker does not know failed: %v", err)
		}
		if w.Key != "process/h1/postgres" || w.Kind != "process" {
			t.Fatalf("got %+v, want process/h1/postgres", w)
		}
		r.Sweep()
	}
	if *requests != 1 {
		t.Errorf("the miss was not cached: %d requests", *requests)
	}
}

func TestDockerErrorSkips(t *testing.T) {
	socket, _ := fakeDocker(t, http.StatusInternalServerError)
	r := New("h1", fakeProc(t, "42", podmanCgroup, "postgres"), socket)
	if w, err := r.Resolve(42); err == nil {
		t.Fatalf("a failed lookup named the process %+v", w)
	}
}
