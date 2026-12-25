package workload

import (
	"os"
	"path/filepath"
	"strings"
)

// Trigger is a systemd timer that starts a service on a schedule.
type Trigger struct {
	Workload, Timer string // the service's workload key; the timer unit
}

// timerDirs hold the enabled timers, in systemd's unit search order, so a
// timer in /etc wins over the same name in the vendor directories.
var timerDirs = []string{
	"etc/systemd/system", "run/systemd/system", "usr/local/lib/systemd/system",
	"usr/lib/systemd/system", "lib/systemd/system",
}

// Timers lists the enabled systemd timers under rootfs, the host's root
// directory, and the services they start: each timer's Unit=, else the
// service of the same name.
func Timers(rootfs, host string) []Trigger {
	seen := map[string]bool{}
	var out []Trigger
	for _, dir := range timerDirs {
		links, _ := filepath.Glob(filepath.Join(rootfs, dir, "timers.target.wants", "*.timer"))
		for _, link := range links {
			timer := filepath.Base(link)
			if seen[timer] {
				continue
			}
			seen[timer] = true
			unit := timerUnit(rootfs, link)
			if unit == "" {
				unit = strings.TrimSuffix(timer, ".timer") + ".service"
			}
			out = append(out, Trigger{Workload: "systemd/" + host + "/" + unit, Timer: timer})
		}
	}
	return out
}

// timerUnit reads Unit= from the timer file a wants link points to,
// resolving absolute links under rootfs; empty when it is unset or the file
// can't be read.
func timerUnit(rootfs, link string) string {
	path := link
	if target, err := os.Readlink(link); err == nil {
		if filepath.IsAbs(target) {
			path = filepath.Join(rootfs, target)
		} else {
			path = filepath.Join(filepath.Dir(link), target)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	section, unit := "", ""
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && section == "[Timer]" && strings.TrimSpace(k) == "Unit" {
			unit = strings.TrimSpace(v)
		}
	}
	return unit
}
