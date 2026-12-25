package workload

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestTimers(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, path string) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	// An absolute link resolves under the root, not the exporter's own /.
	write("usr/lib/systemd/system/backup.timer", "[Unit]\nUnit=wrong.service\n[Timer]\nOnCalendar=daily\nUnit=nightly-backup.service\n")
	link("/usr/lib/systemd/system/backup.timer", "etc/systemd/system/timers.target.wants/backup.timer")
	// No Unit= starts the service of the same name.
	write("lib/systemd/system/logrotate.timer", "[Timer]\nOnCalendar=daily\n")
	link("../logrotate.timer", "lib/systemd/system/timers.target.wants/logrotate.timer")
	// A dangling link still names its service; a duplicate in a later
	// directory is the same timer.
	link("/nowhere/report.timer", "etc/systemd/system/timers.target.wants/report.timer")
	link("/nowhere/report.timer", "usr/lib/systemd/system/timers.target.wants/report.timer")

	got := Timers(root, "h1")
	want := []Trigger{
		{"systemd/h1/nightly-backup.service", "backup.timer"},
		{"systemd/h1/report.service", "report.timer"},
		{"systemd/h1/logrotate.service", "logrotate.timer"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Timers = %v, want %v", got, want)
	}
}
