package req

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jwwsjlm/req/v3/internal/dump"
)

func TestHistoricalHTTP1Retry(t *testing.T) {
	done := make(chan struct{})
	close(done)
	for _, reused := range []bool{false, true} {
		for _, n := range []int64{0, 1, 4096} {
			pc := &persistConn{reused: reused, writeLoopDone: done, nwrite: 123 + n}
			err := pc.mapRoundTripError(&transportRequest{}, 123, transportReadFromServerError{io.EOF})
			var unwritten nothingWrittenError
			if !errors.Is(err, io.EOF) || errors.As(err, &unwritten) != (n == 0) {
				t.Fatalf("written=%d err=%T %v", n, err, err)
			}
			for _, method := range []string{"GET", "POST"} {
				for _, body := range []io.Reader{nil, strings.NewReader("x"), io.NopCloser(strings.NewReader("x"))} {
					r, _ := http.NewRequest(method, "http://example.test", body)
					for _, key := range []string{"", "Idempotency-Key", "X-Idempotency-Key"} {
						if key != "" {
							r.Header[key] = nil
						}
						want := reused && (body == nil || r.GetBody != nil) && (n == 0 || method == "GET" || key != "")
						if pc.shouldRetryRequest(r, err) != want {
							t.Errorf("reused=%t written=%d method=%s body=%T key=%q retry want %t", reused, n, method, body, key, want)
						}
						delete(r.Header, key)
					}
				}
			}
		}
	}
}

func TestHistoricalHTTP1Framing(t *testing.T) {
	for _, pragma := range []string{"no-cache", "other"} {
		for _, control := range []string{"", "private", "no-store"} {
			wire := "HTTP/1.1 204 No Content\r\nPragma: " + pragma + "\r\n"
			want := control
			if control != "" {
				wire += "Cache-Control: " + control + "\r\n"
			} else if pragma == "no-cache" {
				want = pragma
			}
			pc := &persistConn{t: T(), br: bufio.NewReader(strings.NewReader(wire + "\r\n"))}
			resp, err := pc._readResponse(&http.Request{Method: "GET"})
			if err != nil || resp.Header.Get("Cache-Control") != want {
				t.Fatalf("pragma=%q control=%q response=%v err=%v", pragma, control, resp, err)
			}
			resp.Body.Close()
		}
	}
	for _, length := range []string{"", "0", "3", "4", "9223372036854775807"} {
		const header = "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n"
		var cl string
		if length != "" {
			cl = "Content-Length: " + length + "\r\n"
		}
		wire := header + cl + "\r\n3\r\nabc\r\n0\r\n\r\n"
		req := &http.Request{Method: "GET"}
		ref, err := http.ReadResponse(bufio.NewReader(strings.NewReader(wire)), req)
		if err != nil {
			t.Fatal(err)
		}
		ref.Body.Close()
		pc := &persistConn{t: T(), br: bufio.NewReader(strings.NewReader(wire))}
		resp, err := pc._readResponse(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(b) != "abc" || resp.Close != ref.Close || resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
			t.Errorf("chunked with length=%q close=%t size=%d body=%q err=%v", length, resp.Close, resp.ContentLength, b, err)
		}
	}
	for _, size := range []int{16, 63, 512, 4096, 8192} {
		for _, length := range []int{0, 1, size - 1, size, size + 1, 9000} {
			header := "HTTP/1.1 200 OK\r\nx-FiElD: " + strings.Repeat("x", length) + "\r\nTransfer-Encoding: chunked\r\nTrailer: X-End\r\n\r\n"
			const suffix = "3\r\nabc\r\n0\r\nX-End: value\r\n\r\nHTTP/1.1 204 No Content\r\n\r\n"
			var output bytes.Buffer
			tr := T()
			tr.Dump = dump.NewDumper(dumpOptions{&DumpOptions{Output: &output, ResponseHeader: true}})
			a, b := net.Pipe()
			go func() { defer b.Close(); io.WriteString(b, header+suffix) }()
			pc := &persistConn{t: tr, conn: a, readLimit: maxInt64}
			pc.br = bufio.NewReaderSize(pc, size)
			pc.br.Peek(1)
			req := &http.Request{Method: "GET"}
			resp, err := pc._readResponse(req)
			if err != nil || resp.Header.Get("X-Field") != strings.Repeat("x", length) || output.String() != header {
				a.Close()
				t.Fatalf("buffer=%d field=%d dump=%d err=%v", size, length, output.Len(), err)
			}
			data, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(data) != "abc" || resp.Trailer.Get("X-End") != "value" {
				a.Close()
				t.Fatalf("body=%s trailers=%v err=%v", data, resp.Trailer, err)
			}
			rest, err := pc._readResponse(req)
			a.Close()
			if err != nil || rest.StatusCode != 204 || output.String() != header+"HTTP/1.1 204 No Content\r\n\r\n" {
				t.Fatalf("buffer=%d field=%d second response=%v err=%v", size, length, rest, err)
			}
		}
	}
}

func TestHistoricalResponse(t *testing.T) {
	t.Run("without-client", func(t *testing.T) {
		for _, req := range []*Request{nil, {}} {
			resp := &Response{Request: req, Response: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}}
			if got, err := resp.ToString(); got != "ok" || err != nil || !resp.IsSuccessState() || resp.ReceivedAt().IsZero() {
				t.Errorf("standalone response body=%q err=%v", got, err)
			}
			for ct, body := range map[string]string{"application/json": "42", "application/xml": "<n>42</n>", "application/json+xml": "42"} {
				resp.Header = http.Header{"Content-Type": {ct}}
				resp.SetBodyString(body)
				var got int
				if err := resp.Into(&got); err != nil || got != 42 {
					t.Errorf("%s got=%d err=%v", ct, got, err)
				}
			}
			if resp.Dump() != "" || resp.TotalTime() != 0 || resp.TraceInfo().TotalTime != 0 {
				t.Error("standalone response has request metadata")
			}
		}
		var resp Response
		if err := resp.Into(new(int)); err == nil {
			t.Error("empty JSON input succeeded")
		}
	})
	for _, transformed := range [][]byte{nil, {}, []byte("converted")} {
		var calls, closed int32
		c := C().SetResponseBodyTransformer(func([]byte, *Request, *Response) ([]byte, error) {
			calls++
			return transformed, nil
		})
		resp := &Response{Request: c.R(), Response: &http.Response{Body: &trackingBody{strings.NewReader("data"), &closed}}}
		for range 3 {
			b, err := resp.ToBytes()
			if err != nil || !bytes.Equal(b, transformed) || (b == nil) != (transformed == nil) || calls != 1 || closed != 1 {
				t.Errorf("transformed=%#v got=%#v calls=%d closed=%d err=%v", transformed, b, calls, closed, err)
				break
			}
		}
		resp.SetBodyString("override")
		if got, err := resp.ToString(); err != nil || got != "override" || calls != 1 {
			t.Errorf("override=%q calls=%d err=%v", got, calls, err)
		}
		resp.SetBody(nil)
		resp.Body = &trackingBody{strings.NewReader("again"), &closed}
		if _, err := resp.ToBytes(); err != nil || calls != 2 || closed != 2 {
			t.Errorf("reset calls=%d closed=%d err=%v", calls, closed, err)
		}
	}
	for _, n := range []int{0, 1, 511, 512, 513, 8193} {
		payload := strings.Repeat("a", n)
		for _, size := range []int64{-1, 1, int64(n), int64(n + 1), maxResponseBodyPreallocateSize + 1} {
			var closed int32
			body := &trackingBody{strings.NewReader(payload), &closed}
			resp := &Response{Request: C().R(), Response: &http.Response{Body: body, ContentLength: size}}
			if resp.Bytes() != nil || body.Len() != n {
				t.Fatal("cache populated before reading")
			}
			for range 2 {
				s, err := resp.ToString()
				if err != nil || s != payload || resp.String() != payload || closed != 1 {
					t.Fatalf("n=%d hint=%d read=%d close=%d err=%v", n, size, len(s), closed, err)
				}
			}
			resp = &Response{Request: C().R(), Response: &http.Response{ContentLength: size, Body: io.NopCloser(io.MultiReader(strings.NewReader(payload), iotest.ErrReader(io.ErrUnexpectedEOF)))}}
			b, err := resp.ToBytes()
			if err != io.ErrUnexpectedEOF || resp.Err != err || string(b) != payload || resp.String() != payload {
				t.Fatalf("partial n=%d hint=%d len=%d err=%v", n, size, len(b), err)
			}
		}
	}
}

func TestHistoricalResult(t *testing.T) {
	type result struct{ N int }
	t.Run("fallback", func(t *testing.T) {
		for _, ct := range []string{"", "text/plain", "application/json", "application/json+xml"} {
			for _, debug := range []bool{false, true} {
				var logs bytes.Buffer
				c := C().SetLogger(NewLogger(&logs, "", 0))
				if debug {
					c.EnableDebugLog()
				}
				var got int
				resp := &Response{Request: c.R().SetSuccessResult(&got), Response: &http.Response{
					StatusCode: 200, Header: http.Header{"Content-Type": {ct}},
				}}
				resp.SetBodyString("42")
				if err := resp.Into(&got); err != nil || got != 42 || logs.Len() != 0 {
					t.Errorf("manual type=%q got=%d logs=%q err=%v", ct, got, logs.String(), err)
				}
				logs.Reset()
				got = 0
				wantLog := debug && (ct == "" || ct == "text/plain")
				if err := parseResponseBody(c, resp); err != nil || got != 42 || (logs.Len() > 0) != wantLog || wantLog && !strings.HasPrefix(logs.String(), "DEBUG ") {
					t.Errorf("automatic type=%q got=%d logs=%q err=%v", ct, got, logs.String(), err)
				}
			}
		}
	})
	t.Run("failed-decode", func(t *testing.T) {
		for _, code := range []int{200, 400, 500} {
			for _, ct := range []string{"application/json", "application/xml", "text/plain"} {
				c := C()
				r := c.R().SetSuccessResult(&result{}).SetErrorResult(&result{})
				resp := &Response{Request: r, Response: &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {ct}}}}
				resp.SetBodyString("<")
				if err := parseResponseBody(c, resp); err == nil || resp.SuccessResult() != nil || resp.ErrorResult() != nil {
					t.Errorf("code=%d type=%s published a failed decode err=%v", code, ct, err)
				}
			}
		}
	})
	t.Run("transformed-type", func(t *testing.T) {
		for _, code := range []int{200, 400} {
			for _, auto := range []bool{true, false} {
				calls := 0
				c := C().SetResponseBodyTransformer(func(_ []byte, _ *Request, resp *Response) ([]byte, error) {
					calls++
					resp.Header.Set("Content-Type", "application/xml")
					return []byte("<result><N>42</N></result>"), nil
				})
				c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody}, nil
				})
				var got result
				r := c.R().SetSuccessResult(&got).SetErrorResult(&got)
				if !auto {
					r.DisableAutoReadResponse()
				}
				if _, err := r.Get("http://example.test"); err != nil || got.N != 42 || calls != 1 {
					t.Errorf("code=%d auto=%t result=%v calls=%d err=%v", code, auto, got, calls, err)
				}
			}
		}
	})
	t.Run("nil-destination", func(t *testing.T) {
		for _, ct := range []string{"application/json", "application/xml"} {
			resp := &Response{Request: C().R(), Response: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}}}
			resp.SetBodyString("{}")
			if err := resp.Into(nil); err == nil {
				t.Errorf("%s accepted nil destination", ct)
			}
		}
	})
	t.Run("typed-nil", func(t *testing.T) {
		for _, empty := range []any{(*result)(nil), (**result)(nil)} {
			r := C().R().SetSuccessResult(empty).SetErrorResult(empty)
			if r.Result.(*result) == nil || r.Error.(*result) == nil || r.Result == r.Error {
				t.Errorf("destinations for %T: %+v, %+v", empty, r.Result, r.Error)
			}
		}
	})
	t.Run("common-nil", func(t *testing.T) {
		c := C().SetCommonErrorResult((*result)(nil))
		for i := 1; i <= 3; i++ {
			resp := &Response{Request: c.R(), Response: &http.Response{StatusCode: 400}}
			resp.SetBodyString(fmt.Sprintf(`{"N":%d}`, i))
			if err := parseResponseBody(c, resp); err != nil || resp.ErrorResult().(*result).N != i {
				t.Fatalf("common result=%v err=%v", resp.ErrorResult(), err)
			}
		}
	})
	for _, state := range []ResultState{UnknownState, SuccessState, ErrorState} {
		c := C().SetResultStateCheckFunc(func(*Response) ResultState { return state })
		r := c.R().SetSuccessResult(&result{}).SetErrorResult(&result{})
		resp := &Response{Request: r, Response: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}}}
		resp.SetBodyString(`{"N":1}`)
		if err := parseResponseBody(c, resp); err != nil {
			t.Fatal(err)
		}
		c.SetResultStateCheckFunc(func(*Response) ResultState { t.Fatal("result retrieval recomputed state"); return UnknownState })
		if (resp.SuccessResult() != nil) != (state == SuccessState) || (resp.ErrorResult() != nil) != (state == ErrorState) {
			t.Errorf("state=%v success=%v error=%v", state, resp.SuccessResult(), resp.ErrorResult())
		}
	}
	for _, code := range []int{101, 199, 200, 204, 299, 300, 399, 400, 404, 500, 599} {
		for _, ct := range []string{"application/xml", "application/json", "text/plain", ""} {
			for mode := 0; mode < 4; mode++ {
				c := C()
				payload := fmt.Sprintf("{\"N\":%d}", code)
				if ct == "application/xml" {
					payload = fmt.Sprintf("<result><N>%d</N></result>", code)
				}
				if code == 204 {
					payload = ""
				}
				var closed int32
				status := fmt.Sprintf("%d result", code)
				c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: code, Status: status, Header: http.Header{"Content-Type": {ct}}, Body: &trackingBody{strings.NewReader(payload), &closed}}, nil
				})
				var ptr *result
				dest := []any{result{}, new(result), ptr, &ptr}[mode]
				r := c.R().SetSuccessResult(dest).SetErrorResult(dest).SetSuccessResult(nil).SetErrorResult(nil)
				if mode%2 == 1 {
					r.DisableAutoReadResponse()
				}
				resp, err := r.Get("http://example.test")
				if err != nil {
					t.Fatalf("code=%d type=%s mode=%d err=%v", code, ct, mode, err)
				}
				success, fail := code >= 200 && code < 300, code >= 400
				if resp.IsSuccessState() != success || resp.IsErrorState() != fail || resp.GetContentType() != ct {
					t.Fatalf("code=%d state=%v", code, resp.ResultState())
				}
				if (resp.SuccessResult() != nil) != (success && code != 204) || (resp.ErrorResult() != nil) != fail {
					t.Fatalf("code=%d unexpected result", code)
				}
				if success && code != 204 || fail {
					got := resp.SuccessResult()
					if fail {
						got = resp.ErrorResult()
					}
					if got.(*result).N != code || mode == 3 && got != ptr || closed != 1 {
						t.Fatalf("code=%d ct=%s mode=%d got=%v closed=%d", code, ct, mode, got, closed)
					}
				}
				if code < 200 && closed != 0 {
					t.Fatalf("%d auto-read informational response", code)
				}
				if mode%2 == 0 && code >= 200 {
					b, err := io.ReadAll(resp.Body)
					if err != nil || string(b) != payload {
						t.Fatalf("code=%d restored=%q err=%v", code, b, err)
					}
				}
				if code >= 200 && code != 204 {
					var v *result
					err := resp.Into(&v)
					if fail {
						if err == nil || err.Error() != status || v != nil {
							t.Fatalf("code=%d got=%v err=%v", code, v, err)
						}
					} else if err != nil || v == nil || v.N != code {
						t.Fatalf("code=%d got=%v err=%v", code, v, err)
					}
				}
				if closed == 0 || mode%2 == 0 && code >= 200 {
					resp.Body.Close()
				}
			}
		}
	}
}

func TestHistoricalLimits(t *testing.T) {
	for _, limit := range []int{1, 2, 511, 512, 513, 4096} {
		for n := limit - 1; n <= limit+1; n++ {
			for _, hint := range []int64{-1, int64(n)} {
				for _, method := range []string{"GET", "HEAD"} {
					var closed int32
					payload := strings.Repeat("x", n)
					if method == "HEAD" {
						payload = ""
					}
					src := strings.NewReader(payload)
					c := C().SetMaxResponseSize(int64(limit))
					c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: 200, ContentLength: hint, Body: &trackingBody{src, &closed}}, nil
					})
					var dst bytes.Buffer
					resp, err := c.R().SetOutput(&dst).Send(method, "http://example.test")
					overflow := len(payload) > limit
					if errors.Is(err, ErrResponseBodyTooLarge) != overflow || !overflow && err != nil || closed != 1 || resp.Err != err {
						t.Fatalf("limit=%d n=%d hint=%d method=%s closed=%d err=%v", limit, n, hint, method, closed, err)
					}
					want := payload[:min(limit, len(payload))]
					if overflow && hint > 0 {
						want = ""
						if src.Len() != n {
							t.Fatal("read body despite early rejection")
						}
					}
					if dst.String() != want {
						t.Fatalf("limit=%d n=%d hint=%d wrote=%d want=%d", limit, n, hint, dst.Len(), len(want))
					}
				}
			}
		}
	}
}

type downloadWriter struct {
	err, writeErr error
	closed        int
}

func (w *downloadWriter) Write(p []byte) (int, error) { return len(p), w.writeErr }
func (w *downloadWriter) Close() error                { w.closed++; return w.err }

func TestHistoricalDownload(t *testing.T) {
	for _, dest := range []string{"ok", "close", "read", "write", "empty"} {
		t.Run(dest, func(t *testing.T) {
			w := new(downloadWriter)
			var want error
			var src io.Reader = strings.NewReader("part")
			if dest == "close" || dest == "read" {
				w.err = errors.New("flush failed")
				want = w.err
			}
			if dest == "read" {
				want = io.ErrUnexpectedEOF
				src = io.MultiReader(src, iotest.ErrReader(want))
			}
			if dest == "write" {
				want = io.ErrClosedPipe
				w.writeErr = want
			}
			c := C()
			c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(src)}, nil
			})
			r := c.R()
			if dest == "empty" {
				r.SetOutputFile("")
			} else {
				r.SetOutput(w)
			}
			resp, err := r.Get("http://example.test")
			if dest == "empty" {
				if err == nil {
					t.Fatal("accepted empty destination")
				}
			} else if !errors.Is(err, want) || resp.Err != err || w.closed != 1 {
				t.Errorf("closed=%d err=%v want=%v", w.closed, err, want)
			}
		})
	}
	dir := t.TempDir()
	for n := 1; n <= 5; n++ {
		for _, buffered := range []bool{true, false} {
			payload := fmt.Sprintf("{\"value\":%d}", n)
			c := C().SetOutputDirectory(dir)
			c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, nil
			})
			path := filepath.Join("sub", fmt.Sprint(n), "body")
			r := c.R().SetOutputFile(path)
			if buffered {
				r.SetSuccessResult(&map[string]int{})
			}
			if _, err := r.Get("http://example.test"); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, path)
			b, err := os.ReadFile(file)
			if err != nil || string(b) != payload {
				t.Fatalf("buffered=%v got=%q err=%v", buffered, b, err)
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		}
	}
}
