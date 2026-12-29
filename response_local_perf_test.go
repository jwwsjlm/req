package req

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// Run with -cpu=1,4 for one or four HTTP/1.1 workers sharing a client.
func BenchmarkLocalResponse(b *testing.B) {
	jsonBody := func(size int) string {
		const prefix = `{"id":42,"description":"`
		const text = "Sample product description. "
		n := size - len(prefix) - 2
		return prefix + strings.Repeat(text, n/len(text)+1)[:n] + `"}`
	}
	for _, tc := range []struct {
		name, contentType, body string
	}{
		{"JSON128B", "application/json", jsonBody(128)},
		{"JSON1KiB", "application/json", jsonBody(1024)},
		{"JSON8KiB", "application/json", jsonBody(8192)},
		{"JSON64KiB", "application/json", jsonBody(65536)},
		{"ExplicitUTF8", "application/json; charset=utf-8", jsonBody(1024)},
		{"HTML", "text/html", "<!doctype html><html><head><meta charset=utf-8></head><body>你好</body></html>"},
		{"HTML64KiB", "text/html", strings.Repeat("<p>some text</p>", 4096)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			const uri = "/v1/items?id=42"
			payload := []byte(tc.body)
			length := strconv.Itoa(len(payload))
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.RequestURI != uri || r.Proto != "HTTP/1.1" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("Content-Length", length)
				w.Write(payload)
			}))
			var connections atomic.Int64
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			srv.Start()
			defer srv.Close()
			workers := runtime.GOMAXPROCS(0)
			c := C()
			c.Transport.SetProxy(nil).SetMaxConnsPerHost(workers)
			c.Transport.MaxIdleConnsPerHost = workers
			defer c.Transport.CloseIdleConnections()
			url := srv.URL + uri
			get := func() {
				resp, err := c.R().Get(url)
				if err != nil {
					b.Error(err)
					return
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != tc.contentType || !bytes.Equal(resp.Bytes(), payload) {
					b.Errorf("unexpected response: %s, %d bytes", resp.Status, len(resp.Bytes()))
				}
			}
			get()
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					get()
				}
			})
			b.StopTimer()
			n := connections.Load()
			b.ReportMetric(float64(n), "connections")
			if n > int64(workers) {
				b.Fatalf("got %d connections for %d workers, expected reuse", n, workers)
			}
		})
	}
}
