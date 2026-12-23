package contract

import (
	"strings"
	"testing"
)

func TestWriterSortsAndEscapes(t *testing.T) {
	w := NewWriter()
	w.Add(Listener, Gauge, Labels{"port": "80", "host": "b"}, 1)
	w.Add(Listener, Gauge, Labels{"host": "a", "workload": `say "hi"\now`}, 1)
	w.Add(ConnectionBytes, Counter, Labels{"host": "a"}, 1.5e6)

	var b strings.Builder
	if _, err := w.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	want := `# TYPE arcflow_connection_bytes_total counter
arcflow_connection_bytes_total{host="a"} 1.5e+06
# TYPE arcflow_listener gauge
arcflow_listener{host="a",workload="say \"hi\"\\now"} 1
arcflow_listener{host="b",port="80"} 1
`
	if got := b.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if w.Len() != 3 {
		t.Errorf("Len() = %d, want 3", w.Len())
	}
}
