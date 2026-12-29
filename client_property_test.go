package req

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	quicHTTP "github.com/quic-go/quic-go/http3"
)

func TestHistoricalWireDownload(t *testing.T) {
	const host = "alternate.example.test"
	type contextKey struct{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.Header.Get(HeaderOderKey) != "" || r.Header.Get(PseudoHeaderOderKey) != "" {
			t.Errorf("host=%q headers=%v", r.Host, r.Header)
		}
		if r.Method == "POST" {
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != "wire-upload" {
				t.Errorf("h%d upload=%q err=%v", r.ProtoMajor, b, err)
			}
			w.WriteHeader(204)
			return
		}
		data := []byte(strings.Repeat("中文", len(r.URL.Path)*257))
		if r.Header.Get("Accept-Encoding") == "gzip" {
			var buf bytes.Buffer
			z := gzip.NewWriter(&buf)
			z.Write(data)
			z.Close()
			data = buf.Bytes()
			w.Header().Set("Content-Encoding", "gzip")
		}
		w.Header().Set("X-Wire-Size", strconv.Itoa(len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
	})
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	h3server := &quicHTTP.Server{TLSConfig: srv.TLS.Clone(), Handler: handler}
	done := make(chan error, 1)
	go func() { done <- h3server.Serve(udp) }()
	defer func() {
		h3server.Close()
		if err := <-done; err != nil && err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	for _, proto := range []int{1, 2, 3} {
		c := C().SetBaseURL(srv.URL).EnableInsecureSkipVerify().SetTimeout(5 * time.Second)
		c.Transport.SetProxy(nil)
		defer c.CloseIdleConnections()
		switch proto {
		case 1:
			c.Transport.EnableForceHTTP1()
		case 2:
			c.Transport.EnableForceHTTP2()
		case 3:
			c.SetBaseURL("https://" + udp.LocalAddr().String())
			c.Transport.EnableForceHTTP3()
			defer c.Transport.t3.Close()
		}
		for _, size := range []int64{-1, 11} {
			for _, enabled := range []bool{false, true} {
				r := c.R().SetHeader("Host", host).SetBodyString("wire-upload").SetContentLength(size)
				if enabled {
					r.EnableDump()
				} else {
					r.EnableDumpWithoutRequestBody()
				}
				resp, err := r.Post("/upload")
				if err != nil {
					t.Fatal(err)
				}
				if count := strings.Count(resp.Dump(), "wire-upload"); resp.ProtoMajor != proto || count != 0 && !enabled || enabled && count != 1 {
					t.Errorf("h%d size=%d dump enabled=%t count=%d", proto, size, enabled, count)
				}
			}
		}
		for n := 1; n <= 4; n++ {
			var out bytes.Buffer
			var seen int64
			var traced bool
			p := "/" + strings.Repeat("p", n)
			c.Transport.DisableCompression = n%2 == 0
			ctx := context.WithValue(t.Context(), contextKey{}, n)
			req := c.R().SetContext(ctx).EnableTrace().EnableDump().SetOutput(&out).
				SetHeader("Host", host).SetHeader("X-Marker", "once").
				SetHeaderOrder("x-marker", "accept-encoding").SetPseudoHeaderOrder(":method", ":authority", ":scheme", ":path").
				SetDownloadCallbackWithInterval(func(info DownloadInfo) {
					if info.DownloadedSize <= seen {
						t.Fatalf("previous=%d now=%d", seen, info.DownloadedSize)
					}
					seen = info.DownloadedSize
					traced = httptrace.ContextClientTrace(info.Response.Request.RawRequest.Context()) != nil
				}, time.Hour)
			resp, err := req.Get(p)
			if err != nil {
				t.Fatalf("h%d n=%d err=%v", proto, n, err)
			}
			if resp.Request != req || req.GetContextData(contextKey{}) != n || resp.Response.Request == nil ||
				resp.Response.Request.Context().Value(contextKey{}) != n || req.RawRequest.Context().Value(contextKey{}) != n {
				t.Fatalf("h%d n=%d response lost request context", proto, n)
			}
			dump := strings.ToLower(resp.Dump())
			if resp.ProtoMajor != proto || resp.Uncompressed == c.Transport.DisableCompression ||
				strconv.FormatInt(seen, 10) != resp.GetHeader("X-Wire-Size") || !traced ||
				out.String() != strings.Repeat("中文", len(p)*257) ||
				strings.Count(dump, "x-marker: once") != 1 || strings.Count(dump, "x-wire-size:") != 1 {
				t.Fatalf("h%d n=%d proto=%d decoded=%t seen=%d trace=%t bytes=%d dump=%.350q", proto, n, resp.ProtoMajor, resp.Uncompressed, seen, traced, out.Len(), dump)
			}
		}
	}
}

func TestHistoricalEmptyBody(t *testing.T) {
	if got := fmt.Sprintf("%T", NoBody); got != "req.noBody" {
		t.Errorf("public empty-body type changed to %s", got)
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
			t.Errorf("%s length=%d transfer=%v", r.Proto, r.ContentLength, r.TransferEncoding)
		}
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	tr := T().SetProxy(nil)
	tr.TLSClientConfig.InsecureSkipVerify = true
	defer tr.CloseIdleConnections()
	for _, force := range []func() *Transport{tr.EnableForceHTTP1, tr.EnableForceHTTP2} {
		force()
		for _, b := range []io.ReadCloser{nil, NoBody, http.NoBody} {
			r, _ := http.NewRequestWithContext(t.Context(), "POST", s.URL, b)
			resp, err := tr.RoundTrip(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if r.Body != b {
				t.Errorf("changed caller's empty body %T to %T", b, r.Body)
			}
		}
	}
}

func TestHistoricalProtocolSwitch(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Proto) })
	tlsServer := httptest.NewUnstartedServer(h)
	tlsServer.EnableHTTP2 = true
	tlsServer.StartTLS()
	defer tlsServer.Close()
	plain := httptest.NewUnstartedServer(h)
	plain.Config.Protocols = new(http.Protocols)
	plain.Config.Protocols.SetHTTP1(true)
	plain.Config.Protocols.SetUnencryptedHTTP2(true)
	plain.Start()
	defer plain.Close()
	c := C().EnableInsecureSkipVerify().SetTimeout(3 * time.Second)
	tr := c.Transport.SetProxy(nil)
	defer c.CloseIdleConnections()
	for _, step := range []struct {
		config func() *Transport
		url    string
		want   int
	}{
		{tr.EnableForceHTTP2, tlsServer.URL, 2},
		{tr.EnableForceHTTP1, tlsServer.URL, 1},
		{tr.DisableForceHttpVersion, tlsServer.URL, 2},
		{tr.EnableForceHTTP2, plain.URL, 1},
		{tr.EnableForceHTTP3, plain.URL, 1},
		{func() *Transport { tr.DisableHTTP3(); return tr }, tlsServer.URL, 2},
		{tr.EnableH2C, plain.URL, 2},
		{tr.EnableForceHTTP1, plain.URL, 1},
		{tr.EnableForceHTTP2, plain.URL, 2},
		{tr.DisableH2C, plain.URL, 1},
	} {
		step.config()
		resp, err := c.R().Get(step.url)
		if err != nil || resp.ProtoMajor != step.want || resp.String() != resp.Proto {
			t.Errorf("force=%q h2c=%t url=%s want=h%d got=%v err=%v", tr.forceHttpVersion, tr.Options.EnableH2C, step.url, step.want, resp, err)
		}
	}
	for _, firstPlain := range []bool{false, true} {
		var calls atomic.Int32
		tr := T().SetProxy(nil).EnableH2C().EnableForceHTTP2()
		tr.TLSClientConfig.InsecureSkipVerify = true
		tr.SetDial(func(ctx context.Context, network, addr string) (net.Conn, error) {
			dst := tlsServer.Listener.Addr()
			if (calls.Add(1) == 1) == firstPlain {
				dst = plain.Listener.Addr()
			}
			return new(net.Dialer).DialContext(ctx, network, dst.String())
		})
		for i := range 4 {
			cleartext := (i%2 == 0) == firstPlain
			scheme := "https"
			if cleartext {
				scheme = "http"
			}
			r, _ := http.NewRequestWithContext(t.Context(), "GET", scheme+"://local.test:8080/", nil)
			res, err := tr.RoundTrip(r)
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.ProtoMajor != 2 || (res.TLS == nil) != cleartext {
				t.Fatalf("scheme=%s proto=%s tls=%t", scheme, res.Proto, res.TLS != nil)
			}
		}
		tr.CloseIdleConnections()
		if calls.Load() != 2 {
			t.Errorf("expected separate reusable pools for h2 and h2c, dials=%d", calls.Load())
		}
	}
}

func TestHistoricalCachedProbe(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Write(data)
	}))
	defer srv.Close()
	for _, n := range []int{1, 4097, 65537} {
		tr := C().EnableInsecureSkipVerify().Transport.SetProxy(nil)
		tr.EnableHTTP3()
		defer tr.DisableHTTP3()
		defer tr.CloseIdleConnections()
		data := strings.Repeat("x", n)
		r, _ := http.NewRequestWithContext(t.Context(), "POST", srv.URL, io.NopCloser(strings.NewReader(data)))
		res, err := tr.RoundTrip(r)
		if err != nil {
			t.Errorf("one-shot length=%d err=%v", n, err)
			continue
		}
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(got) != data {
			t.Errorf("one-shot length=%d received=%d err=%v", n, len(got), err)
		}
	}
}

func TestHistoricalDial(t *testing.T) {
	type key struct{}
	for _, mode := range []string{"h1", "h2", "h2c"} {
		for _, clone := range []bool{false, true} {
			c := C().SetTimeout(3 * time.Second).SetProxyURL("http://proxy.test").SetProxyURL("")
			proxy, err := c.Proxy(nil)
			if err != nil || proxy == nil || proxy.Host != "proxy.test" {
				t.Fatal("empty proxy argument must preserve the previous setting")
			}
			sentinel := errors.New("custom dial")
			dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				if ctx.Value(key{}) != mode || network != "tcp" || addr != "127.0.0.1:1" {
					t.Errorf("dial with context=%v network=%s addr=%s", ctx.Value(key{}), network, addr)
				}
				return nil, sentinel
			}
			tr := c.Transport.SetProxy(nil).SetDialTLS(dial)
			url := "https://127.0.0.1:1/"
			tr.EnableForceHTTP2()
			if mode == "h1" {
				tr.EnableForceHTTP1()
			}
			if mode == "h2c" {
				url = "http://127.0.0.1:1/"
				tr.EnableH2C().SetDialTLS(dial)
			} else {
				tr.EnableH2C().DisableH2C()
			}
			if clone {
				c = c.Clone()
			}
			_, err = c.R().SetContext(context.WithValue(t.Context(), key{}, mode)).Get(url)
			c.CloseIdleConnections()
			if !errors.Is(err, sentinel) {
				t.Errorf("%s clone=%v custom TLS dial lost: %v", mode, clone, err)
			}
		}
	}
}

func TestHistoricalClone(t *testing.T) {
	for _, v := range [][]string{nil, {}, {"", "item"}} {
		c := C()
		c.QueryParams = map[string][]string{"x": v}
		c.FormData = map[string][]string{"x": v}
		child := c.Clone()
		for _, values := range []map[string][]string{child.QueryParams, child.FormData} {
			if got, ok := values["x"]; !ok || (got == nil) != (v == nil) || !slices.Equal(got, v) {
				t.Errorf("clone lost key or changed slice: %#v, want %#v", values, v)
			}
		}
	}
	for n := 1; n <= 5; n++ {
		var calls []string
		jars := 0
		c := C().SetCommonRetryCount(n).SetCommonHeader("X-Source", "parent").SetCommonQueryParam("q", "v").
			SetCookieJarFactory(func() http.CookieJar { jars++; return customCookieJar{} }).
			SetCommonCookies(&http.Cookie{Name: "shared", Value: "v"}).
			OnBeforeRequest(func(_ *Client, r *Request) error {
				calls = append(calls, "before")
				r.SetQueryParam("key", "value")
				return nil
			})
		c.Transport.SetProxy(nil).SetDial(func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("parent dial") })
		for i := 0; i < n; i++ {
			c.WrapRoundTrip(func(next RoundTripper) RoundTripFunc {
				return func(r *Request) (*Response, error) {
					if r.URL.Query().Get("key") != "value" {
						t.Fatal("client middleware ran before request preparation")
					}
					calls = append(calls, "c"+strconv.Itoa(i))
					return next.RoundTrip(r)
				}
			})
			c.Transport.WrapRoundTrip(func(next http.RoundTripper) HttpRoundTripFunc {
				return func(r *http.Request) (*http.Response, error) {
					if r.Header.Get("X-Source") != "child" || r.Header.Get("Cookie") != "shared=v" {
						t.Fatalf("transport saw %v", r.Header)
					}
					calls = append(calls, "t"+strconv.Itoa(i))
					return next.RoundTrip(r)
				}
			})
		}
		child := c.Clone()
		sentinel := errors.New("child dial")
		child.Transport.SetDial(func(context.Context, string, string) (net.Conn, error) { return nil, sentinel })
		child.SetCommonHeader("X-Source", "child").SetCommonRetryCount(0)
		child.QueryParams["q"][0] = "changed"
		child.OnAfterResponse(func(_ *Client, r *Response) error { calls = append(calls, "child"); return nil })
		_, err := child.R().Get("http://example.test/")
		want := []string{"before"}
		for _, prefix := range []string{"c", "t"} {
			for i := n - 1; i >= 0; i-- {
				want = append(want, prefix+strconv.Itoa(i))
			}
		}
		want = append(want, "child")
		if !errors.Is(err, sentinel) || !slices.Equal(calls, want) {
			t.Fatalf("depth=%d calls=%v want=%v err=%v", n, calls, want, err)
		}
		child.ClearCookies()
		if jars != 3 || len(child.Cookies) != 0 || len(c.Cookies) != 1 || c.Headers.Get("X-Source") != "parent" || c.QueryParams.Get("q") != "v" || c.R().GetRetryOption().MaxRetries != n {
			t.Fatalf("clone changed parent depth=%d jars=%d", n, jars)
		}
	}
}

func TestHistoricalCloneConcurrent(t *testing.T) {
	for _, n := range []int{1, 2, 16} {
		parent := C().SetCommonHeader("X-Key", "parent").SetCommonQueryParam("q", "parent").
			SetCommonCookies(&http.Cookie{Name: "base", Value: "parent", Unparsed: []string{"parent"}}).
			EnableTraceAll().EnableDumpAllTo(io.Discard)
		parent.ProxyConnectHeader = http.Header{"X-Key": {"parent"}}
		clientWrappers := make([]RoundTripWrapper, 1, 2)
		clientWrappers[0] = func(next RoundTripper) RoundTripFunc { return next.RoundTrip }
		parent.WrapRoundTrip(clientWrappers...)
		wrappers := make([]HttpRoundTripWrapper, 1, 2)
		wrappers[0] = func(next http.RoundTripper) HttpRoundTripFunc { return next.RoundTrip }
		parent.Transport.WrapRoundTrip(wrappers...)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				k := strconv.Itoa(i)
				var output bytes.Buffer
				child := parent.Clone().SetCommonHeader("X-Key", k).EnableDumpAllTo(&output)
				defer child.DisableDump()
				child.Dump.DumpDefault([]byte(k))
				if output.String() != k {
					t.Errorf("child %d dump=%q", i, output.String())
				}
				child.QueryParams["q"][0] = k
				child.ProxyConnectHeader["X-Key"][0] = k
				child.Cookies[0].Value = k
				child.Cookies[0].Unparsed[0] = k
				child.WrapRoundTrip(func(next RoundTripper) RoundTripFunc { return next.RoundTrip })
				child.Transport.WrapRoundTrip(func(next http.RoundTripper) HttpRoundTripFunc { return next.RoundTrip })
				child.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Header.Get("X-Key") != k || r.URL.Query().Get("q") != k || httptrace.ContextClientTrace(r.Context()) == nil {
						t.Errorf("child %d headers=%v url=%s", i, r.Header, r.URL)
					}
					return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
				})
				r := child.R().SetContext(t.Context())
				if _, err := r.Get("http://example.test/"); err != nil || r.Context() != t.Context() {
					t.Errorf("request context changed or request failed: %v", err)
				}
			})
		}
		wg.Wait()
		parent.DisableDump()
		if clientWrappers[:2][1] != nil || wrappers[:2][1] != nil {
			t.Fatal("clone appended to shared middleware storage")
		}
		if parent.Headers.Get("X-Key") != "parent" || parent.QueryParams.Get("q") != "parent" ||
			parent.ProxyConnectHeader.Get("X-Key") != "parent" || parent.Cookies[0].Value != "parent" || parent.Cookies[0].Unparsed[0] != "parent" {
			t.Fatal("clone wrote to parent settings")
		}
	}
}

func TestHistoricalRedirect(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		for _, dest := range []string{"example.test:8080", "other.example.test", "other.test"} {
			for _, stop := range []bool{true, false} {
				c := C().SetRedirectPolicy(SensitiveHeadersRedirectPolicy("X-Selected"))
				if stop {
					c.SetRedirectPolicy(NoRedirectPolicy())
				}
				calls := 0
				c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						return &http.Response{StatusCode: code, Header: http.Header{"Location": {"https://" + dest + "/"}}, Body: io.NopCloser(strings.NewReader("first"))}, nil
					}
					if r.Header.Get("X-Keep") != "v" || (r.Header.Get("X-Selected") == "v") != (dest != "other.test") {
						t.Fatalf("code=%d dst=%s headers=%v", code, dest, r.Header)
					}
					return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
				})
				resp, err := c.R().SetHeader("X-Keep", "v").SetHeader("X-Selected", "v").Get("https://api.example.test")
				if err != nil || stop && (calls != 1 || resp.GetStatusCode() != code || resp.String() != "first") || !stop && (calls != 2 || resp.GetStatusCode() != 200) {
					t.Fatalf("code=%d stop=%v calls=%d status=%d err=%v", code, stop, calls, resp.GetStatusCode(), err)
				}
			}
		}
	}
}

func TestHistoricalParallel(t *testing.T) {
	root := t.TempDir()
	for _, workers := range []int{1, 2, 4, 7} {
		for _, size := range []int64{-1, 0, 1, 7, 8, 8 * int64(workers), 10 * int64(workers)} {
			c := C()
			payload := strings.Repeat("0123456789", workers)
			c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == "HEAD" {
					return &http.Response{StatusCode: 200, ContentLength: size, Body: http.NoBody}, nil
				}
				var a, b int64
				if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b); err != nil || a < 0 || b < a || b >= size {
					return nil, fmt.Errorf("bad range %d-%d", a, b)
				}
				return &http.Response{StatusCode: 206, ContentLength: b - a + 1, Body: io.NopCloser(strings.NewReader(payload[a : b+1]))}, nil
			})
			var out bytes.Buffer
			pd := c.NewParallelDownload("http://example.test/file").SetTempRootDir(root).SetOutput(&out).SetConcurrency(workers).SetSegmentSize(8)
			err := pd.Do(t.Context())
			if size <= 0 {
				if err == nil || !strings.Contains(err.Error(), "bad content length") {
					t.Fatalf("size=%d err=%v", size, err)
				}
			} else if err != nil || out.String() != payload[:size] {
				t.Fatalf("workers=%d size=%d got=%q err=%v", workers, size, out.String(), err)
			} else {
				w := &downloadWriter{writeErr: io.ErrClosedPipe}
				if err := pd.SetOutput(w).Do(t.Context()); !errors.Is(err, w.writeErr) || w.closed != 0 {
					t.Errorf("workers=%d size=%d last write err=%v closes=%d", workers, size, err, w.closed)
				}
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatalf("entries=%v err=%v", entries, err)
			}
		}
	}
}

func TestHistoricalTrace(t *testing.T) {
	for _, d := range []time.Duration{time.Nanosecond, time.Millisecond, time.Minute} {
		for i, phase := range []string{"on dns lookup", "on tcp connect", "on tls handshake", "from connection ready to server respond first byte", "from server respond first byte to request completion"} {
			ti := TraceInfo{TotalTime: 5 * d}
			*[]*time.Duration{&ti.DNSLookupTime, &ti.TCPConnectTime, &ti.TLSHandshakeTime, &ti.FirstResponseTime, &ti.ResponseTime}[i] = d
			if got := ti.Blame(); !strings.HasSuffix(got, d.String()+" "+phase) {
				t.Errorf("phase=%d blame=%q", i, got)
			}
		}
		start := time.Unix(100, 0)
		r := C().R()
		r.StartTime = start
		r.responseReturnTime = start.Add(3 * d)
		resp := &Response{Request: r}
		resp.receivedAt = start.Add(-d)
		if resp.TotalTime() != 0 {
			t.Errorf("negative duration=%v", resp.TotalTime())
		}
		resp.receivedAt = time.Time{}
		if resp.TotalTime() != 3*d {
			t.Fatalf("before read elapsed=%s", resp.TotalTime())
		}
		resp.receivedAt = start.Add(4 * d)
		if resp.TotalTime() != 4*d {
			t.Fatalf("after read elapsed=%s", resp.TotalTime())
		}
		r.trace = &clientTrace{}
		r.trace.dnsStart = start.Add(d)
		r.StartTime = time.Time{}
		if resp.TotalTime() != 2*d {
			t.Errorf("elapsed from recorded DNS start=%v", resp.TotalTime())
		}
		if ti := r.TraceInfo(); ti.DNSLookupTime != 2*d || ti.TotalTime != 2*d {
			t.Fatalf("unfinished DNS: %+v", ti)
		}
		r.trace.dnsDone = start.Add(2 * d)
		if ti := r.TraceInfo(); ti.DNSLookupTime != d {
			t.Fatalf("DNS: %+v", ti)
		}
		trace := httptrace.ContextClientTrace(r.trace.createContext(t.Context()))
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 16 {
					trace.DNSStart(httptrace.DNSStartInfo{})
					trace.DNSDone(httptrace.DNSDoneInfo{})
					if r.TraceInfo().DNSLookupTime < 0 {
						t.Error("negative duration")
					}
				}
			})
		}
		wg.Wait()
	}
}

func TestHistoricalDump(t *testing.T) {
	for _, proto := range []int{1, 2} {
		c := tc()
		c.Transport.SetProxy(nil)
		if proto == 1 {
			c.Transport.EnableForceHTTP1()
		} else {
			c.Transport.EnableForceHTTP2()
		}
		var shared bytes.Buffer
		c.EnableDumpAllTo(&shared).SetCommonDumpOptions(&DumpOptions{RequestHeader: true, ResponseHeader: true})
		for n := 1; n <= 4; n++ {
			marker := strings.Repeat("p", n) + "-request"
			r := c.R().SetDumpOptions(&DumpOptions{Async: n%2 == 0, RequestHeader: true, ResponseHeader: true}).EnableDump()
			for i := range 10 * n {
				r.SetHeader("X-Fill-"+strconv.Itoa(i), "ok")
			}
			resp, err := r.SetHeader("X-Marker", marker).Get("/header")
			if err != nil || resp.ProtoMajor != proto {
				t.Fatalf("proto=%d err=%v", proto, err)
			}
			for _, s := range []string{resp.Dump(), shared.String()} {
				if !strings.Contains(s, marker) || !strings.Contains(s, "200") {
					t.Fatalf("missing headers: %q", s)
				}
			}
			shared.Reset()
		}
		c.DisableDump()
		c.CloseIdleConnections()
	}
	dir := t.TempDir()
	for n := 0; n < 3; n++ {
		file := filepath.Join(dir, fmt.Sprint(n))
		c := C().EnableDumpAllToFile(file)
		f := c.dumpOutputCloser.(*os.File)
		clone := c.Clone()
		clone.DisableDump()
		if _, err := f.Stat(); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			c.DisableDump()
		} else if n == 1 {
			c.EnableDumpAllTo(io.Discard)
		} else {
			c.SetCommonDumpOptions(&DumpOptions{Output: io.Discard})
		}
		if _, err := f.Write(nil); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("mode=%d client dump err=%v", n, err)
		}
		c.DisableDump()
		r := c.R().EnableDumpToFile(file)
		f = r.dumpOutputCloser.(*os.File)
		if _, err := r.Get("://"); err == nil {
			t.Fatal("expected URL error")
		}
		if _, err := f.Write(nil); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("mode=%d request dump err=%v", n, err)
		}
	}
}
