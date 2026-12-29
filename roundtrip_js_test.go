//go:build js && wasm

package req

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall/js"
	"testing"
)

func TestHistoricalWASMFetch(t *testing.T) {
	dialErr := errors.New("custom dial")
	tr := T().SetProxy(nil).SetDial(func(context.Context, string, string) (net.Conn, error) {
		return nil, dialErr
	})
	req, _ := http.NewRequest("GET", "http://example.test/", nil)
	if _, err := tr.RoundTrip(req); !errors.Is(err, dialErr) {
		t.Fatalf("custom dial ignored: %v", err)
	}
	if jsFetchMissing || jsFetchDisabled {
		t.Skip("Fetch is unavailable in this runtime")
	}
	global := js.Global()
	defer global.Set("fetch", global.Get("fetch"))
	fetch := js.FuncOf(func(_ js.Value, args []js.Value) any {
		opt := args[1]
		if opt.Get("method").String() != "POST" || opt.Get("mode").String() != "cors" ||
			opt.Get("credentials").String() != "omit" || opt.Get("redirect").String() != "manual" {
			t.Error("wrong Fetch options")
		}
		response := global.Get("Response").New(opt.Get("body"), map[string]any{
			"status": 201, "headers": map[string]any{"Content-Encoding": "gzip"},
		})
		return global.Get("Promise").Call("resolve", response)
	})
	defer fetch.Release()
	global.Set("fetch", fetch)
	for _, n := range []int{0, 1, 257, 65537} {
		data := strings.Repeat("z", n)
		req, _ := http.NewRequest("POST", "https://example.test/", strings.NewReader(data))
		req.Header.Set("js.fetch:mode", "cors")
		req.Header.Set("js.fetch:credentials", "omit")
		req.Header.Set("js.fetch:redirect", "manual")
		res, err := T().RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(got) != data || res.StatusCode != 201 || !res.Uncompressed || res.ContentLength != -1 || len(req.Header) != 0 {
			t.Fatalf("size=%d got=%d status=%d err=%v", n, len(got), res.StatusCode, err)
		}
	}
}
