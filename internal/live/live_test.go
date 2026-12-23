package live

import (
	"regexp"
	"strings"
	"testing"
)

func TestSelectorOnlyNarrowsArcflowMetrics(t *testing.T) {
	const sel = `job="arcflow-exporter"`
	series := regexp.MustCompile(`arcflow_[a-z_]+(\{[^}]*\})?`)
	for name, q := range liveQueries(sel) {
		ms := series.FindAllStringSubmatch(q, -1)
		switch name {
		case "up", "alerts":
			if len(ms) > 0 || strings.Contains(q, sel) {
				t.Errorf("%s: %s", name, q)
			}
			continue
		}
		if len(ms) == 0 {
			t.Errorf("%s has no ArcFlow metric: %s", name, q)
		}
		for _, m := range ms {
			if !strings.Contains(m[1], sel) {
				t.Errorf("%s: %s lacks the selector in %s", name, m[0], q)
			}
		}
	}
}
