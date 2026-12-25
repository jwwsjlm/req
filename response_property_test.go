package req

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestHistoricalResponse(t *testing.T) {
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

func TestHistoricalDownload(t *testing.T) {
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
