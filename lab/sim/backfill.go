package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// backfill plays the scenario over the window before now, one scrape interval
// at a time, and imports into VictoriaMetrics what its scrapes would have
// stored: each target's samples with the scrape's job, instance, and up. It
// stops where the network already has data, so it never overlaps a live run.
func backfill(sc *Scenario, vm string, window, step time.Duration) error {
	from := time.Now().Add(-window).Truncate(step)
	until, err := firstSample(vm, sc.Network, window)
	if err != nil {
		return err
	}
	s := newSim(sc, "")
	batches := map[string]*bytes.Buffer{} // import query -> samples
	add := func(job, instance string, labels map[string]string, body string, ts int64) error {
		q := url.Values{"extra_label": {"job=" + job, "instance=" + instance}}
		for _, k := range slices.Sorted(maps.Keys(labels)) {
			q.Add("extra_label", k+"="+labels[k])
		}
		key := q.Encode()
		b := batches[key]
		if b == nil {
			b = &bytes.Buffer{}
			batches[key] = b
		}
		for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
			if line != "" && !strings.HasPrefix(line, "#") {
				fmt.Fprintf(b, "%s %d\n", line, ts)
			}
		}
		if b.Len() > 8<<20 {
			delete(batches, key)
			return post(vm, key, b)
		}
		return nil
	}

	steps := 0
	for el := time.Duration(0); from.Add(el).Before(until); el += step {
		s.tick(el, step.Seconds())
		ts := from.Add(el).UnixMilli()
		for i := range sc.Hosts {
			h := &sc.Hosts[i]
			if time.Duration(h.JoinAt) > el || s.left[h.Name] {
				continue
			}
			body := "up 0"
			if !s.down[h.Name] {
				var b strings.Builder
				s.metrics(h).WriteTo(&b)
				body = b.String() + "up 1"
			}
			if err := add("arcflow-exporter", h.Address+":9810", h.Labels, body, ts); err != nil {
				return err
			}
		}
		for _, d := range sc.Devices {
			body := fmt.Sprintf("sim_device_info{device=%q} 1\nup 1", d.Name)
			if err := add("devices", d.Address+":"+strconv.Itoa(d.Port), nil, body, ts); err != nil {
				return err
			}
		}
		steps++
	}
	for key, b := range batches {
		if err := post(vm, key, b); err != nil {
			return err
		}
	}
	slog.Info("Backfilled", "network", sc.Network, "from", from.Format(time.RFC3339), "until", until.Format(time.RFC3339), "scrapes", steps)
	return nil
}

// firstSample returns when the network's first sample in the window was
// written, or now when it has none.
func firstSample(vm, network string, window time.Duration) (time.Time, error) {
	q := fmt.Sprintf(`min(tfirst_over_time(arcflow_exporter_info{network=%q}[%ds]))`, network, int(window.Seconds()))
	resp, err := http.Get(vm + "/api/v1/query?" + url.Values{"query": {q}}.Encode())
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return time.Time{}, fmt.Errorf("query first sample: %w", err)
	}
	if len(out.Data.Result) == 0 {
		return time.Now(), nil
	}
	v, _ := out.Data.Result[0].Value[1].(string)
	sec, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("query first sample: %w", err)
	}
	return time.Unix(int64(sec), 0), nil
}

func post(vm, query string, body *bytes.Buffer) error {
	resp, err := http.Post(vm+"/api/v1/import/prometheus?"+query, "text/plain", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("import: %s", resp.Status)
	}
	return nil
}
