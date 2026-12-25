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

// fakeDocker serves status and body for every request on a Unix socket and
// counts the requests.
func fakeDocker(t *testing.T, status int, body string) (socket string, requests *int) {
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
		w.Write([]byte(body))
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
	socket, requests := fakeDocker(t, http.StatusNotFound, "")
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
	socket, _ := fakeDocker(t, http.StatusInternalServerError, "")
	r := New("h1", fakeProc(t, "42", podmanCgroup, "postgres"), socket)
	if w, err := r.Resolve(42); err == nil {
		t.Fatalf("a failed lookup named the process %+v", w)
	}
}

func TestUserCgroupsAreUntrusted(t *testing.T) {
	user := "0::/user.slice/user-1000.slice/user@1000.service/app.slice/"
	for name, cgroup := range map[string]string{
		"container ID": user + strings.Repeat("ab", 32) + "\n",
		"unit":         user + "nginx.service\n",
	} {
		socket, requests := fakeDocker(t, http.StatusOK, `{"Name":"/victim"}`)
		r := New("h1", fakeProc(t, "42", cgroup, "evil"), socket)
		w, err := r.Resolve(42)
		if err != nil || w.Key != "systemd/h1/user@1000.service" || *requests != 0 {
			t.Errorf("spoofed %s: got %+v, %v after %d Docker requests, want systemd/h1/user@1000.service and none", name, w, err, *requests)
		}
	}
}

func TestSystemCgroupsAreNamed(t *testing.T) {
	socket, requests := fakeDocker(t, http.StatusOK, `{"Name":"/web"}`)
	r := New("h1", fakeProc(t, "42", "0::/system.slice/docker-"+strings.Repeat("ab", 32)+".scope\n", "nginx"), socket)
	if w, err := r.Resolve(42); err != nil || w.Key != "container/h1/web" || *requests != 1 {
		t.Errorf("got %+v, %v after %d requests, want container/h1/web", w, err, *requests)
	}
	r = New("h1", fakeProc(t, "43", "0::/system.slice/nginx.service\n", "nginx"), "")
	if w, _ := r.Resolve(43); w.Key != "systemd/h1/nginx.service" {
		t.Errorf("got %+v, want systemd/h1/nginx.service", w)
	}
}

func TestRunning(t *testing.T) {
	socket, _ := fakeDocker(t, http.StatusOK, `{"Name":"/web"}`)
	root := t.TempDir()
	for pid, cgroup := range map[string]string{
		"1":   "0::/init.scope\n",
		"2":   "0::/\n", // a kernel thread
		"10":  "0::/system.slice/getty@tty1.service\n",
		"11":  "0::/system.slice/getty@tty1.service\n",
		"20":  "0::/system.slice/docker-" + strings.Repeat("ab", 32) + ".scope\n",
		"30":  "0::/user.slice/user-1000.slice/user@1000.service/app.slice/x.service\n",
		"net": "",
	} {
		os.MkdirAll(filepath.Join(root, pid), 0o755)
		os.WriteFile(filepath.Join(root, pid, "cgroup"), []byte(cgroup), 0o644)
		os.WriteFile(filepath.Join(root, pid, "comm"), []byte("x\n"), 0o644)
	}
	got := strings.Join(New("h1", root, socket).Running(), " ")
	if want := "container/h1/web systemd/h1/getty@tty1.service systemd/h1/user@1000.service"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOversizedInspectFails(t *testing.T) {
	socket, _ := fakeDocker(t, http.StatusOK, `{"Name":"/web","Config":{"Image":"`+strings.Repeat("a", 2<<20)+`"}}`)
	r := New("h1", fakeProc(t, "42", podmanCgroup, "postgres"), socket)
	if w, err := r.Resolve(42); err == nil {
		t.Fatalf("a response over 1 MiB was decoded: %q", w.Key)
	}
}
