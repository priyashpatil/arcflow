package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/priyashpatil/arcflow/internal/live"
)

// fakeRuler is a Prometheus that has one firing alert, with its
// ALERTS_FOR_STATE, and serves it with annotations at /api/v1/alerts.
type fakeRuler struct {
	srv       *httptest.Server
	alertsBad atomic.Bool
	mu        sync.Mutex
	queries   []string
}

func newFakeRuler(t *testing.T) *fakeRuler {
	f := &fakeRuler{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/alerts" {
			if f.alertsBad.Load() {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("<html>upstream 10.9.9.9 down</html>"))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"alerts":[
				{"labels":{"alertname":"Down","severity":"critical","team":"net"},"annotations":{"summary":"web-1 is down"},"state":"firing"},
				{"labels":{"alertname":"Down","severity":"critical","team":"db"},"annotations":{"summary":"other"},"state":"firing"}]}}`))
			return
		}
		q := r.FormValue("query")
		f.mu.Lock()
		f.queries = append(f.queries, q)
		f.mu.Unlock()
		result := `[]`
		switch {
		case strings.HasPrefix(q, "ALERTS{"):
			result = `[{"metric":{"__name__":"ALERTS","alertname":"Down","alertstate":"firing","severity":"critical","team":"net"},"value":[1,"1"]}]`
		case strings.HasPrefix(q, "ALERTS_FOR_STATE{"):
			result = `[{"metric":{"__name__":"ALERTS_FOR_STATE","alertname":"Down","severity":"critical","team":"net"},"value":[1,"1766484000"]}]`
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":` + result + `}}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// A viewer reads a firing alert by ID with its annotations from the alerts
// API; an alert not firing is 404; an unreachable alerts API is a generic
// error, not its body.
func TestAlertDetail(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")
	viewer := e.is.token(t, "arcflow", "af-viewer")
	f := newFakeRuler(t)

	b := e.want(t, 201, "POST", "/api/v1alpha1/datasources", admin, "application/json",
		`{"name":"prom","kind":"prometheus","url":"`+f.srv.URL+`","alert_selector":"team=\"net\"","poll_interval_seconds":5}`)
	var ds struct{ ID uuid.UUID }
	_ = json.Unmarshal(b, &ds)
	t.Cleanup(func() { e.want(t, 204, "DELETE", "/api/v1alpha1/datasources/"+ds.ID.String(), admin, "", "") })

	id := live.AlertID(ds.ID, map[string]string{"alertname": "Down", "severity": "critical", "team": "net"})
	path := "/api/v1alpha1/alerts/" + id
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, _ := e.do(t, "GET", path, viewer, "", "")
		if resp.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("alert never appeared: %d", resp.StatusCode)
		}
		time.Sleep(50 * time.Millisecond)
	}

	var got AlertDetail
	b = e.want(t, 200, "GET", path, viewer, "", "")
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Name != "Down" || got.DatasourceID != ds.ID || got.Datasource != "prom" ||
		got.ActiveSince == nil || got.ActiveSince.Unix() != 1766484000 || got.Annotations["summary"] != "web-1 is down" ||
		got.AnnotationsError != nil || got.Labels["alertstate"] != "" {
		t.Errorf("alert: %s", b)
	}
	f.mu.Lock()
	queries := strings.Join(f.queries, "\n")
	f.mu.Unlock()
	if !strings.Contains(queries, `ALERTS{alertstate="firing", team="net", severity!="none"}`) {
		t.Errorf("alert queries: %s", queries)
	}

	var list Page[AlertDetail]
	b = e.want(t, 200, "GET", "/api/v1alpha1/alerts", viewer, "", "")
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != id || list.Items[0].Annotations["summary"] != "web-1 is down" || list.NextCursor != nil {
		t.Errorf("list: %s", b)
	}

	f.alertsBad.Store(true)
	b = e.want(t, 200, "GET", "/api/v1alpha1/alerts", viewer, "", "")
	if !strings.Contains(string(b), `"annotations_error":"the alerts API could not be reached"`) {
		t.Errorf("list, unreachable alerts API: %s", b)
	}
	b = e.want(t, 200, "GET", path, viewer, "", "")
	if !strings.Contains(string(b), `"annotations":null`) || !strings.Contains(string(b), `"annotations_error":"the alerts API could not be reached"`) ||
		strings.Contains(string(b), "10.9.9.9") {
		t.Errorf("unreachable alerts API: %s", b)
	}

	e.want(t, 404, "GET", "/api/v1alpha1/alerts/0123456789abcdef", viewer, "", "")
	e.want(t, 401, "GET", path, "", "", "")
}

// alert_selector and alerts_url are checked like selector and url, and
// null or "" clears them.
func TestDatasourceAlertSettings(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")
	const path = "/api/v1alpha1/datasources"
	for _, extra := range []string{
		`"alert_selector":"team"`, `"alert_selector":"team=\"a\"} or vector(1"`,
		`"alerts_url":"ftp://vmalert"`, `"alerts_url":"http://vmalert/?a=b"`, `"alerts_url":"http://u:p@vmalert"`,
	} {
		e.want(t, 422, "POST", path, admin, "application/json", `{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1",`+extra+`}`)
	}
	b := e.want(t, 201, "POST", path, admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1","alert_selector":"team=\"net\"","alerts_url":"http://127.0.0.1:8880","enabled":false}`)
	if !strings.Contains(string(b), `"alert_selector":"team=\"net\""`) || !strings.Contains(string(b), `"alerts_url":"http://127.0.0.1:8880"`) {
		t.Fatalf("create: %s", b)
	}
	var ds struct{ ID string }
	_ = json.Unmarshal(b, &ds)
	if b := e.want(t, 200, "GET", path, admin, "", ""); !strings.Contains(string(b), `"alerts_url":"http://127.0.0.1:8880"`) {
		t.Errorf("list: %s", b)
	}
	b = e.want(t, 200, "PATCH", path+"/"+ds.ID, admin, mergePatch, `{"alert_selector":null,"alerts_url":""}`)
	if !strings.Contains(string(b), `"alert_selector":null`) || !strings.Contains(string(b), `"alerts_url":null`) {
		t.Errorf("clear: %s", b)
	}
}

// Stored credentials never follow the alerts API to another server.
func TestAlertsURLKeepsCredentials(t *testing.T) {
	e := setup(t)
	admin := e.is.token(t, "arcflow", "af-admin")
	b := e.want(t, 201, "POST", "/api/v1alpha1/datasources", admin, "application/json",
		`{"name":"vm","kind":"victoriametrics","url":"http://127.0.0.1:1","auth_type":"bearer","bearer_token":"t","enabled":false}`)
	var ds struct{ ID string }
	_ = json.Unmarshal(b, &ds)
	e.want(t, 422, "PATCH", "/api/v1alpha1/datasources/"+ds.ID, admin, mergePatch, `{"alerts_url":"http://127.0.0.2:8880"}`)
	e.want(t, 200, "PATCH", "/api/v1alpha1/datasources/"+ds.ID, admin, mergePatch, `{"alerts_url":"http://127.0.0.1:1/vmalert"}`)
}
