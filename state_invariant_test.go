package req

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jwwsjlm/req/v3/internal/charsets"
	"github.com/jwwsjlm/req/v3/internal/compress"
)

// X numbers refer to the original counterexamples in docs/19-invariants.md.
func TestReqStateInvariant(t *testing.T) {
	const url = "https://example.test/x"
	t.Run("M1-limit", func(t *testing.T) {
		for length := range 5 {
			data := "abcd"[:length]
			for limit := int64(1); limit <= 3; limit++ {
				for word := range 256 {
					r := maxResponseBodyReader{r: io.NopCloser(strings.NewReader(data)), n: limit, limit: limit}
					pos := 0
					var terminal error
					for step := range 4 {
						size := word >> (2 * step) & 3
						end := min(pos+size, length, int(limit))
						if terminal == nil && size > 0 {
							if pos == length {
								terminal = io.EOF
							} else if pos+size > int(limit) && length > int(limit) {
								terminal = ErrResponseBodyTooLarge
							}
						}
						buf := make([]byte, size)
						n, err := r.Read(buf)
						if !errors.Is(err, terminal) || string(buf[:n]) != data[pos:end] || r.n != limit-int64(end) {
							t.Fatalf("length %d limit %d word %d step %d n %d err %v", length, limit, word, step, n, err)
						}
						pos = end
					}
				}
			}
		}
	})
	t.Run("X1-cookie", func(t *testing.T) {
		c := C().SetCommonCookies(&http.Cookie{Name: "a", Value: "1"}).
			OnBeforeRequest(func(_ *Client, r *Request) error {
				if r.RetryAttempt == 0 {
					return io.ErrUnexpectedEOF
				}
				return nil
			})
		var seen []string
		c.GetClient().Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			seen = append(seen, r.Header.Get("Cookie"))
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		res := c.Get(url).SetRetryCount(2).SetRetryFixedInterval(0).
			SetRetryCondition(func(*Response, error) bool { return true }).Do()
		if res.Err != nil || len(seen) != 2 || seen[0] != "a=1" || seen[1] != "a=1" {
			t.Fatalf("cookies %q, err %v", seen, res.Err)
		}
	})
	t.Run("X2-backoff", func(t *testing.T) {
		for _, cap := range []time.Duration{1, 2, 3, time.Second, 1<<63 - 1} {
			for _, base := range []time.Duration{1, cap} {
				for _, n := range []int{1, 2, 62, 63, 1024} {
					if got := backoffInterval(base, cap)(nil, n); got <= 0 || got > cap {
						t.Fatalf("base=%v cap=%v attempt=%d got=%v", base, cap, n, got)
					}
				}
			}
		}
	})
	t.Run("X3-replaceBody", func(t *testing.T) {
		c := C()
		var sent int
		c.GetClient().Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent++
			defer r.Body.Close()
			if b, err := io.ReadAll(r.Body); err != nil || string(b) != "b" || r.GetBody == nil {
				t.Fatalf("body %q, can replay %v, err %v", b, r.GetBody != nil, err)
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		for _, prev := range []any{strings.NewReader("a"), map[string]int{"a": 1}, "old"} {
			for _, next := range []any{"b", []byte("b"), func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("b")), nil
			}} {
				sent = 0
				r := c.Post(url).SetBody(prev).SetBody(next).SetRetryCount(1).SetRetryFixedInterval(0).
					SetRetryCondition(func(*Response, error) bool { return true })
				if res := r.Do(); res.Err != nil || sent != 2 {
					t.Fatalf("%T to %T sent %d times, err %v", prev, next, sent, res.Err)
				}
			}
		}
	})
	t.Run("X4-cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := errors.New("first")
		c := C().OnBeforeRequest(func(*Client, *Request) error { return first })
		r := c.Get(url).SetRetryCount(1).SetRetryFixedInterval(0).
			SetRetryHook(func(*Response, error) { cancel() })
		if res := r.Do(ctx); res.Err != first || ctx.Err() != context.Canceled || r.RetryAttempt != 1 {
			t.Fatalf("err %v, ctx %v, attempt %d", res.Err, ctx.Err(), r.RetryAttempt)
		}
	})
	t.Run("X5-openOutput", func(t *testing.T) {
		c := C()
		var closes int32
		body := &trackingBody{strings.NewReader("x"), &closes}
		c.GetClient().Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, ContentLength: 1, Body: body}, nil
		})
		res := c.Get(url).SetOutputFile(t.TempDir()).Do()
		if res.Err == nil || res.Response == nil || closes != 1 {
			t.Fatalf("err %v, closes %d", res.Err, closes)
		}
	})
	t.Run("X6-range", func(t *testing.T) {
		c := C()
		c.GetClient().Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			res := &http.Response{StatusCode: 200, ContentLength: 2, Body: http.NoBody}
			if r.Method == "GET" {
				res.Body = io.NopCloser(strings.NewReader("ab"))
			}
			return res, nil
		})
		var out strings.Builder
		err := c.NewParallelDownload(url).SetConcurrency(2).SetSegmentSize(1).
			SetTempRootDir(t.TempDir()).SetOutput(&out).Do(t.Context())
		if err == nil || out.Len() != 0 {
			t.Fatalf("output %q, err %v", out.String(), err)
		}
	})
	t.Run("X7-order", func(t *testing.T) {
		c := C()
		sent := 0
		c.GetClient().Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
			sent++
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		for n := 1; n <= 9; n += 2 {
			r := c.Post(url).SetOrderedFormData(make([]string, n)...)
			for _, req := range []*Request{r, c.Post(url).EnableForceMultipart().EnableForceChunkedEncoding().SetOrderedFormData(r.OrderedFormData...)} {
				if res := req.Do(); sent != 0 || !errors.Is(res.Err, errBadOrderedFormData) {
					t.Fatalf("items=%d sent %d, err %v", n, sent, res.Err)
				}
			}
		}
	})
	t.Run("X12-deflate", func(t *testing.T) {
		var closes int32
		body := &trackingBody{strings.NewReader("\x03\x00"), &closes}
		r := compress.NewCompressReader(body, "deflate")
		if b, err := io.ReadAll(r); err != nil || len(b) != 0 {
			t.Fatalf("decoded %q, err %v", b, err)
		}
		if err := r.Close(); err != nil || closes != 1 {
			t.Fatalf("err %v, underlying closes %d", err, closes)
		}
	})
	t.Run("X13-charset", func(t *testing.T) {
		raw := "\xff\xfeA\x00"
		enc, _ := charsets.FindEncoding([]byte(raw))
		if enc == nil {
			t.Fatal("expected UTF-16LE")
		}
		want, err := enc.NewDecoder().String(raw)
		if err != nil {
			t.Fatal(err)
		}
		r := newAutoDecodeReadCloser(io.NopCloser(strings.NewReader(raw)), T())
		defer r.Close()
		var p [8]byte
		n, err := r.Read(p[:])
		if err != nil && err != io.EOF || string(p[:n]) != want {
			t.Fatalf("got %x, want %x, err %v", p[:n], want, err)
		}
	})
}
