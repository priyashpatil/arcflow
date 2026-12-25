// Command arcflow serves the live topology map: it polls the metrics
// database, stores the topology in PostgreSQL, and serves the API and web
// app. `arcflow healthcheck` probes a running server, for container health
// checks; `arcflow openapi` prints the OpenAPI document, which the web
// app's client is generated from. See docs/architecture/server.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/priyashpatil/arcflow/internal/api"
	"github.com/priyashpatil/arcflow/internal/auth"
	"github.com/priyashpatil/arcflow/internal/db"
	"github.com/priyashpatil/arcflow/internal/ipranges"
	"github.com/priyashpatil/arcflow/internal/poll"
	"github.com/priyashpatil/arcflow/internal/provision"
	"github.com/priyashpatil/arcflow/internal/secrets"
	"github.com/priyashpatil/arcflow/internal/secrets/keys"
	"github.com/priyashpatil/arcflow/internal/topology/store"
	"github.com/priyashpatil/arcflow/internal/view"
	"github.com/priyashpatil/arcflow/web"
)

var version = "dev" // set with -ldflags "-X main.version=..."

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	slog.SetDefault(log)
	if err := loadConfigFile(os.Getenv("ARCFLOW_CONFIG_FILE")); err != nil {
		log.Error("read config file", "err", err)
		os.Exit(1)
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if len(os.Args) > 1 && os.Args[1] == "openapi" {
		os.Stdout.Write(api.OpenAPI(version))
		return
	}
	if err := run(log); err != nil {
		log.Error("arcflow stopped", "err", err)
		os.Exit(1)
	}
}

// loadConfigFile sets each NAME=VALUE line of the file as a setting, unless
// the environment already sets it. Blank lines and # comments are skipped.
func loadConfigFile(path string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("%s:%d: want NAME=VALUE", path, i+1)
		}
		if _, set := os.LookupEnv(strings.TrimSpace(k)); !set {
			os.Setenv(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	return nil
}

// env reads a setting, falling back to def.
func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// envFile reads a setting from NAME, else from the file NAME_FILE names.
func envFile(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	if f := os.Getenv(name + "_FILE"); f != "" {
		b, err := os.ReadFile(f)
		return strings.TrimSpace(string(b)), err
	}
	return "", nil
}

func duration(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}

func list(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// hiddenPorts reads ARCFLOW_HIDDEN_PORTS, the ports whose links the
// architecture lens hides, as port=kind pairs such as 22=SSH or
// 9100-9101=monitoring; unset keeps the defaults, and set but empty hides
// nothing.
func hiddenPorts() (map[int]string, error) {
	v, set := os.LookupEnv("ARCFLOW_HIDDEN_PORTS")
	if !set {
		return view.DefaultPlumbing, nil
	}
	out := map[int]string{}
	for _, item := range list(v) {
		ports, kind, ok := strings.Cut(item, "=")
		lo, hi, isRange := strings.Cut(ports, "-")
		if !isRange {
			hi = lo
		}
		a, errA := strconv.Atoi(strings.TrimSpace(lo))
		z, errZ := strconv.Atoi(strings.TrimSpace(hi))
		if kind = strings.TrimSpace(kind); !ok || kind == "" || errA != nil || errZ != nil || a < 1 || z > 65535 || a > z {
			return nil, fmt.Errorf("ARCFLOW_HIDDEN_PORTS %q: want port=kind pairs such as 22=SSH,9100-9101=monitoring", item)
		}
		for p := a; p <= z; p++ {
			out[p] = kind
		}
	}
	return out, nil
}

// iconCDN is the base URL of icons by name; set but empty turns them off, so
// the page loads no icon unless an override names its URL.
func iconCDN() string {
	if v, set := os.LookupEnv("ARCFLOW_ICON_CDN"); set {
		return v
	}
	return view.DefaultIconBase
}

// origins lists where icons may load from: the icon CDN's origin, unless it
// is this server, and each extra origin, or "https:" for any https URL.
func origins(iconBase string, extra []string) ([]string, error) {
	var out []string
	if u, err := url.Parse(iconBase); err == nil && u.Host != "" {
		out = append(out, strings.ToLower(u.Scheme+"://"+u.Host))
	}
	for _, o := range extra {
		u, err := url.Parse(o)
		switch {
		case o == "https:":
		case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Contains(u.Host, "*") ||
			strings.TrimSuffix(u.Path, "/") != "" || u.RawQuery != "":
			return nil, fmt.Errorf("ARCFLOW_ICON_ORIGINS %q: want an origin such as https://icons.example.com, or https:", o)
		default:
			o = strings.ToLower(u.Scheme + "://" + u.Host)
		}
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out, nil
}

// prefixes parses ARCFLOW_TRUSTED_PROXIES: addresses or CIDR prefixes.
func prefixes(v []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range v {
		p, err := netip.ParsePrefix(s)
		if a, aerr := netip.ParseAddr(s); aerr == nil {
			p, err = a.Prefix(a.BitLen())
		}
		if err != nil {
			return nil, fmt.Errorf("ARCFLOW_TRUSTED_PROXIES %q: want an address or a CIDR prefix", s)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func keyProvider() (keys.Provider, error) {
	switch p := env("ARCFLOW_SECRETS_PROVIDER", "local"); p {
	case "local":
		cur, err := envFile("ARCFLOW_SECRETS_KEY")
		if err != nil {
			return nil, err
		}
		prev, err := envFile("ARCFLOW_SECRETS_PREVIOUS_KEY")
		if err != nil {
			return nil, err
		}
		if cur == "" {
			return keys.Unconfigured{}, nil
		}
		return keys.NewLocal(cur, prev)
	case "openbao":
		// The token and secret ID files are kept, not read once, so a renewed
		// token or rotated secret ID in them is picked up; see keys.OpenBao.
		return keys.NewOpenBao(os.Getenv("ARCFLOW_OPENBAO_ADDR"), keys.Auth{
			Token:        os.Getenv("ARCFLOW_OPENBAO_TOKEN"),
			TokenFile:    os.Getenv("ARCFLOW_OPENBAO_TOKEN_FILE"),
			RoleID:       os.Getenv("ARCFLOW_OPENBAO_ROLE_ID"),
			SecretIDFile: os.Getenv("ARCFLOW_OPENBAO_SECRET_ID_FILE"),
			AppRoleMount: os.Getenv("ARCFLOW_OPENBAO_APPROLE_MOUNT"),
		}, os.Getenv("ARCFLOW_OPENBAO_MOUNT"), os.Getenv("ARCFLOW_OPENBAO_KEY"))
	default:
		return nil, fmt.Errorf("ARCFLOW_SECRETS_PROVIDER %q: want local or openbao", p)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dbURL, err := envFile("ARCFLOW_DATABASE_URL")
	if err != nil || dbURL == "" {
		return errors.Join(errors.New("ARCFLOW_DATABASE_URL is required"), err)
	}
	roleMap := map[string]string{}
	for _, pair := range list(os.Getenv("ARCFLOW_OIDC_ROLE_MAP")) {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			return fmt.Errorf("ARCFLOW_OIDC_ROLE_MAP: %q is not value=role", pair)
		}
		roleMap[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	verifier, err := auth.New(auth.Config{
		Issuer:    os.Getenv("ARCFLOW_OIDC_ISSUER"),
		Audiences: list(os.Getenv("ARCFLOW_OIDC_AUDIENCE")),
		RoleClaim: os.Getenv("ARCFLOW_OIDC_ROLE_CLAIM"),
		RoleMap:   roleMap,
		WebClient: os.Getenv("ARCFLOW_OIDC_CLIENT_ID"),
	})
	if err != nil {
		return err
	}
	structureEvery, err := duration("ARCFLOW_STRUCTURE_INTERVAL", 2*time.Minute)
	if err != nil {
		return err
	}
	archiveAfter, err := duration("ARCFLOW_ARCHIVE_AFTER", 24*time.Hour)
	if err != nil {
		return err
	}
	if structureEvery < 10*time.Second || archiveAfter < 2*structureEvery {
		return errors.New("ARCFLOW_STRUCTURE_INTERVAL must be at least 10s and ARCFLOW_ARCHIVE_AFTER at least twice it")
	}
	retireAfter, err := duration("ARCFLOW_RETIRE_AFTER", time.Hour)
	if err != nil {
		return err
	}
	if retireAfter < 2*structureEvery || retireAfter > archiveAfter {
		return errors.New("ARCFLOW_RETIRE_AFTER must be at least twice ARCFLOW_STRUCTURE_INTERVAL and at most ARCFLOW_ARCHIVE_AFTER")
	}
	retention, err := duration("ARCFLOW_RETENTION", 90*24*time.Hour)
	if err != nil {
		return err
	}
	auditRetention, err := duration("ARCFLOW_AUDIT_RETENTION", 365*24*time.Hour)
	if err != nil {
		return err
	}
	provider, err := keyProvider()
	if err != nil {
		return err
	}
	direction := env("ARCFLOW_DEFAULT_DIRECTION", "right")
	if !strings.Contains(" right down left up ", " "+direction+" ") {
		return fmt.Errorf("ARCFLOW_DEFAULT_DIRECTION %q: want right, down, left, or up", direction)
	}
	// Only the web app shows times in this zone; everything stored and sent
	// is an instant.
	timeZone := os.Getenv("ARCFLOW_TIMEZONE")
	if _, err := time.LoadLocation(timeZone); err != nil || timeZone == "Local" {
		return fmt.Errorf("ARCFLOW_TIMEZONE %q: want an IANA time zone such as UTC or Europe/Berlin", timeZone)
	}
	plumbing, err := hiddenPorts()
	if err != nil {
		return err
	}
	iconBase := iconCDN()
	iconOrigins, err := origins(iconBase, list(os.Getenv("ARCFLOW_ICON_ORIGINS")))
	if err != nil {
		return err
	}
	proxies, err := prefixes(list(os.Getenv("ARCFLOW_TRUSTED_PROXIES")))
	if err != nil {
		return err
	}
	download, err := strconv.ParseBool(env("ARCFLOW_IP_RANGES_DOWNLOAD", "true"))
	if err != nil {
		return fmt.Errorf("ARCFLOW_IP_RANGES_DOWNLOAD: want true or false: %w", err)
	}
	ranges := ipranges.New(ipranges.Config{Download: download, Dir: os.Getenv("ARCFLOW_IP_RANGES_DIR"), Log: log})
	dsFile := os.Getenv("ARCFLOW_DATASOURCES_FILE")
	var provisioned []provision.Datasource
	if dsFile != "" {
		if provisioned, err = provision.Load(dsFile); err != nil {
			return err
		}
	}

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	for attempt := 0; ; attempt++ {
		if err = db.Migrate(ctx, pool); err == nil {
			break
		}
		if attempt == 30 || ctx.Err() != nil {
			return fmt.Errorf("migrate: %w", err)
		}
		log.Info("waiting for the database", "err", err)
		time.Sleep(2 * time.Second)
	}
	q := db.New(pool)
	sec := secrets.New(provider)
	if err := rewrap(ctx, q, sec, log); err != nil {
		log.Error("rewrap secrets", "err", err)
	}
	// The poll manager's first Sync, in Run, starts what this changed.
	if dsFile != "" {
		r, err := provision.Apply(ctx, pool, sec, provisioned)
		if err != nil {
			return fmt.Errorf("apply %s: %w", dsFile, err)
		}
		log.Info("applied the datasources file", "path", dsFile, "created", r.Created, "updated", r.Updated,
			"deleted", r.Deleted, "unchanged", r.Unchanged)
	} else if n, err := q.ReleaseProvisionedDatasources(ctx); err != nil {
		return err
	} else if n > 0 {
		log.Info("ARCFLOW_DATASOURCES_FILE is unset; the datasources it set can now be changed in ArcFlow", "count", n)
		if err := audit(ctx, q, "datasources file", "datasource.release", map[string]any{"count": n}); err != nil {
			return err
		}
	}

	polls := poll.New(q, store.New(pool, store.Windows{ArchiveAfter: archiveAfter, Retention: retention}, ranges), sec,
		poll.Config{StructureEvery: structureEvery, ArchiveAfter: archiveAfter, RetireAfter: retireAfter}, log)
	go polls.Run(ctx)
	go ranges.Run(ctx)
	go func() {
		for t := time.NewTicker(24 * time.Hour); ; {
			if n, err := q.DeleteOldAuditEvents(ctx, time.Now().Add(-auditRetention)); err != nil && ctx.Err() == nil {
				log.Error("delete old audit events", "err", err)
			} else if n > 0 {
				log.Info("deleted old audit events", "count", n)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()

	mux := http.NewServeMux()
	handler := api.New(mux, pool, polls, sec, verifier, api.Config{
		Version:          version,
		OIDCIssuer:       os.Getenv("ARCFLOW_OIDC_ISSUER"),
		OIDCClientID:     os.Getenv("ARCFLOW_OIDC_CLIENT_ID"),
		OIDCScopes:       list(env("ARCFLOW_OIDC_SCOPES", "openid,profile,email")),
		IconBase:         iconBase,
		IconOrigins:      iconOrigins,
		DefaultDirection: direction,
		TrustedProxies:   proxies,
		Retention:        retention,
		TimeZone:         timeZone,
		Plumbing:         plumbing,
	}, log)
	mux.Handle("/", web.Handler(os.Getenv("ARCFLOW_OIDC_ISSUER"), iconOrigins))

	// No ReadTimeout or WriteTimeout: either would end event streams, which
	// stay open for as long as a map does; huma bounds each body read.
	srv := &http.Server{
		Addr: env("ARCFLOW_LISTEN", ":8080"), Handler: handler,
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("arcflow listening", "addr", srv.Addr, "version", version)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// rewrap moves every secret onto the current key, logs and audits the
// count, and warns about secrets left on an older key.
func rewrap(ctx context.Context, q *db.Queries, sec *secrets.Store, log *slog.Logger) error {
	n, failed, err := sec.Rotate(ctx, q, log)
	if err != nil {
		return err
	}
	if failed > 0 {
		log.Warn("secrets left on an older key or provider; see the rewrap errors", "count", failed)
	}
	if n == 0 {
		return nil
	}
	log.Info("rewrapped secrets onto the current key", "count", n)
	return audit(ctx, q, "key rotation", "secrets.rewrap", map[string]any{"count": n, "failed": failed})
}

// audit records a change the server made on its own.
func audit(ctx context.Context, q *db.Queries, actor, action string, details map[string]any) error {
	id, _ := uuid.NewV7()
	d, _ := json.Marshal(details)
	return q.InsertAuditEvent(ctx, db.InsertAuditEventParams{ID: id, ActorType: "system", ActorName: actor, Action: action, Details: d})
}

// healthcheck probes /healthz on the local listener.
func healthcheck() int {
	_, port, err := net.SplitHostPort(env("ARCFLOW_LISTEN", ":8080"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}
