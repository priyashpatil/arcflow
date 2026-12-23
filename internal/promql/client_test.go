package promql

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A datasource that redirects, here to another port on the same host, gets
// an error, and the redirect target never sees the credentials.
func TestRefusesRedirects(t *testing.T) {
	var reached atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
	}))
	defer target.Close()
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer ds.Close()

	c, err := New(Config{URL: ds.URL, BearerToken: "s3cr3t", Headers: map[string]string{"X-Scope-OrgID": "prod"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Query(context.Background(), "up", time.Now())
	if err == nil || !strings.Contains(err.Error(), "redirected") || reached.Load() {
		t.Fatalf("err = %v, target reached = %v", err, reached.Load())
	}
}

// An error carries a Prometheus API error, truncated, but never another
// body, which could be any page the URL reaches.
func TestErrorsDoNotReflectBodies(t *testing.T) {
	body := ""
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(body))
	}))
	defer ds.Close()
	c, _ := New(Config{URL: ds.URL})
	for _, tc := range []struct{ body, want, not string }{
		{"<html>s3cr3t</html>", "400 Bad Request, not a Prometheus API response", "s3cr3t"},
		{`{"message":"s3cr3t"}`, "not a Prometheus API response", "s3cr3t"},
		{`{"status":"error","errorType":"bad_data","error":"` + strings.Repeat("x", 300) + `"}`, "bad_data", strings.Repeat("x", 201)},
	} {
		body = tc.body
		_, err := c.Query(context.Background(), "up", time.Now())
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.not) {
			t.Errorf("body %.40s: err = %v", tc.body, err)
		}
	}
}

func TestRefusesQueryAndFragment(t *testing.T) {
	for _, u := range []string{"http://vm:8428/?tenant=1", "http://vm:8428/#x", "http://vm:8428?"} {
		if _, err := New(Config{URL: u}); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
}

// The client keeps no PEM after building its TLS settings.
func TestDropsTLSMaterial(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)},
		&x509.Certificate{SerialNumber: big.NewInt(1)}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	c, err := New(Config{URL: "https://vm", TLSCAPEM: cert, TLSClientCertPEM: cert,
		TLSClientKeyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}))})
	if err != nil {
		t.Fatal(err)
	}
	if c.cfg.TLSClientKeyPEM != "" || c.cfg.TLSCAPEM != "" {
		t.Error("the client kept PEM material")
	}
}

func TestRefusesLargeResponses(t *testing.T) {
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[],"pad":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", maxResponse)))
		_, _ = w.Write([]byte(`"}}`))
	}))
	defer ds.Close()
	c, _ := New(Config{URL: ds.URL})
	if _, err := c.Query(context.Background(), "up", time.Now()); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v", err)
	}
}

// Alerts reads GET <alerts URL>/api/v1/alerts, the datasource URL when unset,
// with the datasource's auth and headers.
func TestAlerts(t *testing.T) {
	var gotPath, gotAuth, gotOrg string
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		gotPath, gotAuth, gotOrg = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Scope-OrgID")
		_, _ = w.Write([]byte(`{"status":"success","data":{"alerts":[{"labels":{"alertname":"Down"},"annotations":{"summary":"s"},"state":"firing","activeAt":"2026-12-23T10:00:00Z","value":"1e+00"}]}}`))
	}))
	defer ds.Close()
	for _, tc := range []struct{ url, alerts, want string }{
		{ds.URL + "/prom", "", "/prom/api/v1/alerts"},
		{"http://127.0.0.1:1", ds.URL + "/vmalert/", "/vmalert/api/v1/alerts"},
	} {
		c, err := New(Config{URL: tc.url, AlertsURL: tc.alerts, BearerToken: "t", Headers: map[string]string{"X-Scope-OrgID": "o"}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Alerts(context.Background())
		if err != nil || len(got) != 1 || got[0].Annotations["summary"] != "s" || got[0].Labels["alertname"] != "Down" {
			t.Fatalf("%s: %v %+v", tc.want, err, got)
		}
		if gotPath != tc.want || gotAuth != "Bearer t" || gotOrg != "o" {
			t.Errorf("request %s %q %q, want %s", gotPath, gotAuth, gotOrg, tc.want)
		}
	}
}

func TestRefusesBadAlertsURL(t *testing.T) {
	for _, u := range []string{"ftp://vm", "http://", "http://vm/?x=1", "http://vm/#x", "http://u:p@vm"} {
		if _, err := New(Config{URL: "http://vm", AlertsURL: u}); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
}

// The alerts API gets the same redirect refusal and body rule as queries.
func TestAlertsRefusesRedirectsAndBodies(t *testing.T) {
	ds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/r/api/v1/alerts" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<html>s3cr3t</html>"))
	}))
	defer ds.Close()
	c, _ := New(Config{URL: ds.URL + "/r"})
	if _, err := c.Alerts(context.Background()); err == nil || !strings.Contains(err.Error(), "redirected") {
		t.Errorf("redirect: %v", err)
	}
	c, _ = New(Config{URL: ds.URL})
	if _, err := c.Alerts(context.Background()); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("body: %v", err)
	}
}
