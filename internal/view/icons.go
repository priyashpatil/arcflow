package view

import (
	_ "embed"
	"slices"
	"strings"
)

// The dashboard-icons SVG names at one upstream commit. To move to a newer
// commit, change it here and run go generate ./internal/view.
//
//go:generate go run ./iconsgen a3b1928ca23eb004d33577c7473474aeb0d58bef dashboard-icons.txt
//go:embed dashboard-icons.txt
var iconList string

// iconCommit is the commit the list was read at, from its first line.
var iconCommit, iconNames = parseIcons(iconList)

// DefaultIconBase serves the listed icons, pinned to the listed commit so no
// name the server guesses can disappear.
var DefaultIconBase = "https://cdn.jsdelivr.net/gh/homarr-labs/dashboard-icons@" + iconCommit + "/svg"

func parseIcons(s string) (string, map[string]bool) {
	head, rest, _ := strings.Cut(s, "\n")
	names := map[string]bool{}
	for _, n := range strings.Split(rest, "\n") {
		if n != "" {
			names[n] = true
		}
	}
	return strings.TrimPrefix(head, "# dashboard-icons "), names
}

// iconName returns the listed icon for a workload's image or unit name, or
// "" when none matches. Each name is tried as written, then without
// trailing versions, hashes, and server-like suffixes, then without a
// version or daemon "d" on its last word: "postgresql@18-main.service" ->
// postgresql, "redis-server" -> redis, "mysqld" -> mysql.
func iconName(image, name string) string {
	for _, s := range []string{image, name} {
		for _, c := range iconCandidates(s) {
			if iconNames[c] {
				return c
			}
		}
	}
	return ""
}

// outsideIcon returns the listed icon for an outside service, by its
// organization or else its domain's first label: "AWS" -> aws, "Google
// Cloud" -> google-cloud, "DigitalOcean" -> digital-ocean, "sentry.io" ->
// sentry; "" when none is listed.
func outsideIcon(org, domain string) string {
	cands := []string{orgIcons[org], strings.ToLower(strings.ReplaceAll(org, " ", "-"))}
	for _, d := range []string{org, domain} {
		if label, _, ok := strings.Cut(d, "."); ok {
			cands = append(cands, label)
		}
	}
	for _, c := range cands {
		if c != "" && c != "internet" && iconNames[c] {
			return c
		}
	}
	return ""
}

// orgIcons are the organizations whose icon name their name does not give.
var orgIcons = map[string]string{"DigitalOcean": "digital-ocean", "Let's Encrypt": "lets-encrypt"}

func iconCandidates(s string) []string {
	base := baseName(s)
	if base == "" {
		return nil
	}
	out := []string{base}
	words := strings.Split(base, "-")
	for len(words) > 1 {
		w := words[len(words)-1]
		if !isVersion(w) && !isHash(w) && !trailers[w] {
			break
		}
		words = words[:len(words)-1]
		out = append(out, strings.Join(words, "-"))
	}
	last := out[len(out)-1]
	if t := strings.TrimRight(last, "0123456789."); t != last && t != "" {
		out = append(out, t)
	}
	if t, ok := strings.CutSuffix(last, "d"); ok && len(t) > 2 {
		out = append(out, t)
	}
	return out
}

// baseName reduces an image or unit name to a lower-case name:
// "ghcr.io/acme/web:1.2" -> web, "getty@tty1.service" -> getty,
// "node_exporter.service" -> node-exporter.
func baseName(s string) string {
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		s = s[i+1:]
	}
	s, _, _ = strings.Cut(s, ":")
	s, _, _ = strings.Cut(s, "@")
	for _, suffix := range []string{".service", ".socket", ".timer"} {
		s = strings.TrimSuffix(s, suffix)
	}
	return strings.ToLower(strings.ReplaceAll(s, "_", "-"))
}

// trailers are last words that name a role rather than the software.
var trailers = map[string]bool{"server": true, "daemon": true, "main": true, "svc": true}

// isVersion reports a word such as "17", "v2", or "1.27".
func isVersion(w string) bool {
	w = strings.TrimPrefix(w, "v")
	return w != "" && w[0] >= '0' && w[0] <= '9' && strings.Trim(w, "0123456789.") == ""
}

// isHash reports a word such as a git commit or a pod template hash.
func isHash(w string) bool {
	return len(w) >= 7 && strings.Trim(w, "0123456789abcdef") == "" && strings.ContainsAny(w, "0123456789")
}

// category sorts a workload into a broad kind, by its name and image, then
// by a well-known port, so the map can show a fitting generic icon when no
// listed icon matches.
func category(n *GNode) string {
	if n.Type != "workload" {
		return ""
	}
	name := baseName(n.Name)
	words := append(strings.Split(name, "-"), strings.Split(baseName(n.Attrs["image"]), "-")...)
	has := func(set map[string]bool) bool {
		return slices.ContainsFunc(words, func(w string) bool { return set[w] })
	}
	switch {
	case slices.Contains(words, "exporter"):
		return "exporter"
	case strings.HasPrefix(name, "systemd-") || systemServices[name]:
		return "system"
	case has(databases) || slices.ContainsFunc(n.Endpoints, func(ep string) bool {
		return databasePorts[ep[strings.LastIndexByte(ep, '/')+1:]]
	}):
		return "database"
	case has(proxies):
		return "proxy"
	}
	return ""
}

var (
	databases = set("postgres", "postgresql", "mysql", "mysqld", "mariadb", "redis", "valkey", "mongo", "mongod",
		"mongodb", "memcached", "clickhouse", "cassandra", "scylla", "etcd", "pgbouncer", "pgpool", "elasticsearch",
		"opensearch", "influxdb", "couchdb")
	databasePorts = set("5432", "6432", "3306", "6379", "27017", "9042", "11211", "2379", "9200", "8123")
	proxies       = set("proxy", "haproxy", "nginx", "envoy", "traefik", "gateway", "ingress", "balancer", "lb", "squid",
		"varnish", "openresty")
	systemServices = set("systemd", "init", "ssh", "sshd", "cron", "crond", "rsyslog", "dbus", "chrony", "chronyd",
		"getty", "polkit", "snapd", "udisks2", "cups", "avahi-daemon", "networkmanager", "unattended-upgrades",
		"multipathd", "irqbalance", "auditd")
)

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}
