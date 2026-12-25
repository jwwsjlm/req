package req

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"

	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHistoricalClone(t *testing.T) {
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
		// More segments than workers can hang. TestHistoricalParallelCompletion isolates that schedule.
		for _, size := range []int64{-1, 0, 1, 7, 8, 8 * int64(workers)} {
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
			}
			select {
			case <-pd.doneCh:
			default:
				t.Fatal("workers not stopped")
			}
			if _, err := os.Stat(pd.tempDir); !os.IsNotExist(err) {
				t.Fatalf("temp dir not cleaned: %v", err)
			}
		}
	}
}

func TestHistoricalTrace(t *testing.T) {
	for _, d := range []time.Duration{time.Nanosecond, time.Millisecond, time.Minute} {
		start := time.Unix(100, 0)
		r := C().R()
		r.StartTime = start
		r.responseReturnTime = start.Add(3 * d)
		resp := &Response{Request: r}
		if resp.TotalTime() != 3*d {
			t.Fatalf("before read elapsed=%s", resp.TotalTime())
		}
		resp.receivedAt = start.Add(4 * d)
		if resp.TotalTime() != 4*d {
			t.Fatalf("after read elapsed=%s", resp.TotalTime())
		}
		r.trace = &clientTrace{dnsStart: start.Add(d)}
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
			resp, err := c.R().EnableDump().SetHeader("X-Marker", marker).Get("/header")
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
