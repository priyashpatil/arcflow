// Package promql queries a Prometheus-compatible HTTP API: Prometheus,
// VictoriaMetrics, or anything serving /api/v1/query and query_range.
package promql

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config is how to reach one datasource. Secret values arrive decrypted.
type Config struct {
	URL              string
	Username         string // basic auth when set
	Password         string
	BearerToken      string
	Headers          map[string]string
	TLSCAPEM         string
	TLSClientCertPEM string
	TLSClientKeyPEM  string
	TLSSkipVerify    bool
	Timeout          time.Duration // per query; default 30 s
	// Selector holds label matchers, such as job="arcflow-exporter", that
	// every query for ArcFlow's own metrics adds; empty matches all.
	Selector string
	// AlertSelector holds label matchers the ALERTS queries add; empty
	// matches every alert but severity="none".
	AlertSelector string
	// AlertsURL is the base URL of a Prometheus-compatible alerts API, such
	// as vmalert's; empty uses URL.
	AlertsURL string
}

// maxResponse is the largest response body read; a larger one fails.
const maxResponse = 32 << 20

// Client runs queries against one datasource.
type Client struct {
	cfg    Config
	base   *url.URL
	alerts *url.URL // base of the alerts API
	http   *http.Client
}

// Sample is one series of an instant vector.
type Sample struct {
	Labels map[string]string
	Value  float64
}

// Series is one series of a range matrix.
type Series struct {
	Labels map[string]string
	Points []Point
}

// Point is one value at one time.
type Point struct {
	T time.Time
	V float64
}

// New builds a client; it fails on a bad URL or TLS material.
func New(cfg Config) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return nil, fmt.Errorf("invalid datasource URL %q", cfg.URL)
	}
	if strings.ContainsAny(cfg.URL, "?#") {
		return nil, errors.New("datasource URL must not have a query or fragment")
	}
	alerts := base
	if cfg.AlertsURL != "" {
		alerts, err = url.Parse(strings.TrimRight(cfg.AlertsURL, "/"))
		if err != nil || (alerts.Scheme != "http" && alerts.Scheme != "https") || alerts.Host == "" {
			return nil, fmt.Errorf("invalid alerts URL %q", cfg.AlertsURL)
		}
		if strings.ContainsAny(cfg.AlertsURL, "?#") {
			return nil, errors.New("alerts URL must not have a query or fragment")
		}
		if alerts.User != nil {
			return nil, errors.New("alerts URL must not carry credentials; the datasource's auth applies to it")
		}
	}
	tc := &tls.Config{InsecureSkipVerify: cfg.TLSSkipVerify} //nolint:gosec // an explicit admin choice
	if cfg.TLSCAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.TLSCAPEM)) {
			return nil, errors.New("invalid TLS CA certificate")
		}
		tc.RootCAs = pool
	}
	if cfg.TLSClientCertPEM != "" {
		cert, err := tls.X509KeyPair([]byte(cfg.TLSClientCertPEM), []byte(cfg.TLSClientKeyPEM))
		if err != nil {
			return nil, fmt.Errorf("invalid TLS client certificate: %w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	cfg.TLSCAPEM, cfg.TLSClientKeyPEM = "", ""
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tc
	// Redirects are refused, so credentials and headers never follow a
	// datasource to another scheme, host, or port.
	hc := &http.Client{Transport: tr, Timeout: cfg.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{cfg: cfg, base: base, alerts: alerts, http: hc}, nil
}

// Selector returns the label matchers queries for ArcFlow's metrics add.
func (c *Client) Selector() string { return c.cfg.Selector }

// AlertSelector returns the label matchers the ALERTS queries add.
func (c *Client) AlertSelector() string { return c.cfg.AlertSelector }

// ActiveAlert is one alert from an alerts API.
type ActiveAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	State       string            `json:"state"`
}

// Alerts reads the active alerts, with their annotations, from the alerts
// API: GET <alerts URL>/api/v1/alerts, which Prometheus, vmalert, and
// rulers like them serve.
func (c *Client) Alerts(ctx context.Context) ([]ActiveAlert, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.alerts.String()+"/api/v1/alerts", nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		Alerts []ActiveAlert `json:"alerts"`
	}
	if err := c.do(req, &data); err != nil {
		return nil, err
	}
	return data.Alerts, nil
}

// Query runs an instant query at t.
func (c *Client) Query(ctx context.Context, expr string, t time.Time) ([]Sample, error) {
	form := url.Values{"query": {expr}, "time": {formatTime(t)}}
	var data struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	}
	if err := c.post(ctx, "/api/v1/query", form, &data); err != nil {
		return nil, err
	}
	if data.ResultType != "vector" {
		return nil, fmt.Errorf("query returned %.20q, want vector", data.ResultType)
	}
	out := make([]Sample, 0, len(data.Result))
	for _, r := range data.Result {
		_, v, err := point(r.Value)
		if err != nil {
			return nil, err
		}
		out = append(out, Sample{Labels: r.Metric, Value: v})
	}
	return out, nil
}

// QueryRange runs a range query over [start, end] every step.
func (c *Client) QueryRange(ctx context.Context, expr string, start, end time.Time, step time.Duration) ([]Series, error) {
	form := url.Values{
		"query": {expr}, "start": {formatTime(start)}, "end": {formatTime(end)},
		"step": {strconv.FormatFloat(step.Seconds(), 'f', -1, 64)},
	}
	var data struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		} `json:"result"`
	}
	if err := c.post(ctx, "/api/v1/query_range", form, &data); err != nil {
		return nil, err
	}
	if data.ResultType != "matrix" {
		return nil, fmt.Errorf("range query returned %.20q, want matrix", data.ResultType)
	}
	out := make([]Series, 0, len(data.Result))
	for _, r := range data.Result {
		s := Series{Labels: r.Metric, Points: make([]Point, 0, len(r.Values))}
		for _, raw := range r.Values {
			t, v, err := point(raw)
			if err != nil {
				return nil, err
			}
			s.Points = append(s.Points, Point{t, v})
		}
		out = append(out, s)
	}
	return out, nil
}

func (c *Client) post(ctx context.Context, path string, form url.Values, data any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.String()+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.do(req, data)
}

// do sends req with the datasource's headers and auth and decodes the data
// of a Prometheus API response into data.
func (c *Client) do(req *http.Request, data any) error {
	req.Header.Set("Accept", "application/json")
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	switch {
	case c.cfg.BearerToken != "":
		req.Header.Set("Authorization", "Bearer "+c.cfg.BearerToken)
	case c.cfg.Username != "":
		req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("datasource redirected (%d) to %.200q; set its URL to the final address", resp.StatusCode, resp.Header.Get("Location"))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if len(body) > maxResponse {
		return fmt.Errorf("datasource response larger than %d MiB", maxResponse>>20)
	}
	var env struct {
		Status    string          `json:"status"`
		Data      json.RawMessage `json:"data"`
		ErrorType string          `json:"errorType"`
		Error     string          `json:"error"`
	}
	// Only a Prometheus API error reaches the caller; any other body could be
	// a page from whatever the URL points at.
	if err := json.Unmarshal(body, &env); err != nil || (env.Status != "success" && env.Status != "error") {
		slog.Debug("datasource response", "status", resp.StatusCode, "body", fmt.Sprintf("%.200s", body))
		return fmt.Errorf("datasource returned %d %s, not a Prometheus API response", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if env.Status != "success" {
		return fmt.Errorf("datasource error (%.200s): %.200s", env.ErrorType, env.Error)
	}
	return json.Unmarshal(env.Data, data)
}

func point(raw [2]any) (time.Time, float64, error) {
	ts, ok := raw[0].(float64)
	s, ok2 := raw[1].(string)
	if !ok || !ok2 {
		return time.Time{}, 0, errors.New("malformed sample")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return time.Time{}, 0, errors.New("malformed sample value")
	}
	return time.UnixMilli(int64(ts * 1000)), v, nil
}

func formatTime(t time.Time) string {
	return strconv.FormatFloat(float64(t.UnixMilli())/1000, 'f', 3, 64)
}
