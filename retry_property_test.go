package req

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestHistoricalRetry(t *testing.T) {
	for _, declared := range []int64{-1, 0, 1, maxRetryBodyDrainSize, maxRetryBodyDrainSize + 1} {
		for _, actual := range []int{0, 1, maxRetryBodyDrainSize, maxRetryBodyDrainSize + 1, 1 << 16} {
			var closed int32
			body := &trackingBody{Reader: strings.NewReader(strings.Repeat("x", actual)), closed: &closed}
			closeRetryResponseBody(&Response{Response: &http.Response{ContentLength: declared, Body: body}})
			want := 0
			if declared >= 0 && declared <= maxRetryBodyDrainSize {
				want = min(actual, maxRetryBodyDrainSize)
			}
			if got := actual - body.Len(); got != want || closed != 1 {
				t.Errorf("declared=%d actual=%d drained=%d want=%d closes=%d", declared, actual, got, want, closed)
			}
		}
	}
	for limit := 0; limit <= 4; limit++ {
		for failures := 0; failures <= 5; failures++ {
			for _, before := range []bool{false, true} {
				var attempts, sends, after, hooks int
				var closed int32
				c := C().OnBeforeRequest(func(_ *Client, r *Request) error {
					attempts++
					if before && attempts <= failures {
						return io.ErrUnexpectedEOF
					}
					return nil
				}).OnAfterResponse(func(*Client, *Response) error { after++; return nil })
				c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if int(closed) != sends || r.URL.Query().Get("try") != strconv.Itoa(attempts-1) || r.Header.Get("Cookie") != "local=one" {
						t.Fatalf("attempt=%d sends=%d closed=%d url=%s cookie=%q", attempts, sends, closed, r.URL, r.Header.Get("Cookie"))
					}
					sends++
					code := 200
					if attempts <= failures {
						code = 503
					}
					return &http.Response{StatusCode: code, ContentLength: 2, Body: &trackingBody{strings.NewReader("ok"), &closed}}, nil
				})
				r := c.R().DisableAutoReadResponse().SetRetryCount(limit).SetRetryFixedInterval(0).
					SetQueryParam("try", "0").SetCookies(&http.Cookie{Name: "local", Value: "one"})
				r.SetRetryCondition(func(resp *Response, err error) bool {
					if resp.Request != r || r.GetRetryOption().MaxRetries != limit {
						t.Fatal("retry lost request/options")
					}
					return err != nil || resp.StatusCode == 503
				}).SetRetryHook(func(resp *Response, err error) {
					hooks++
					resp.Request.SetQueryParam("try", strconv.Itoa(hooks))
				})
				resp, err := r.Get("http://example.test")
				want := min(limit, failures)
				wantSends := want + 1
				if before {
					wantSends -= min(failures, want+1)
				}
				if attempts != want+1 || hooks != want || r.RetryAttempt != want || sends != wantSends || after != sends {
					t.Fatalf("limit=%d failures=%d before=%v attempts=%d hooks=%d sends=%d after=%d", limit, failures, before, attempts, hooks, sends, after)
				}
				if before && failures > limit {
					if !errors.Is(err, io.ErrUnexpectedEOF) || resp.Request != r {
						t.Fatalf("before: %v", err)
					}
				} else {
					if err != nil || resp.IsSuccessState() != (failures <= limit) || int(closed) != sends-1 {
						t.Fatalf("status=%d closed=%d sends=%d err=%v", resp.GetStatusCode(), closed, sends, err)
					}
					resp.Body.Close()
				}
			}
		}
	}
}

func TestHistoricalRetryOrdering(t *testing.T) {
	for n := 1; n <= 6; n++ {
		for match := -1; match < n; match++ {
			failure := errors.New("attempt failed")
			ctx, cancel := context.WithCancel(t.Context())
			var got, want []int
			c := C().OnBeforeRequest(func(*Client, *Request) error { return failure })
			r := c.R().SetContext(ctx).SetRetryCount(1).SetRetryFixedInterval(0)
			for i := 1; i <= n; i++ {
				r.AddRetryCondition(func(resp *Response, err error) bool {
					if err != failure || resp.Request.RetryAttempt != 0 {
						t.Fatal("condition lost original attempt")
					}
					got = append(got, i)
					resp.Err = fmt.Errorf("condition %d: %w", i, resp.Err)
					return i == match+1
				}).AddRetryHook(func(resp *Response, err error) {
					if err != failure || resp.Request.RetryAttempt != 1 {
						t.Fatal("hook lost original error or attempt")
					}
					got = append(got, -i)
					resp.Err = fmt.Errorf("hook %d: %w", i, resp.Err)
					cancel()
				})
			}
			for i := n; i >= max(1, match+1); i-- {
				want = append(want, i)
			}
			if match >= 0 {
				for i := n; i > 0; i-- {
					want = append(want, -i)
				}
			}
			res, err := r.Get("http://example.test/")
			cancel()
			if !slices.Equal(got, want) || err != res.Err || !errors.Is(err, failure) || strings.Count(err.Error(), ": ") != len(want) {
				t.Fatalf("n=%d match=%d got=%v want=%v err=%v", n, match, got, want, err)
			}
		}
	}
}

func TestHistoricalFailure(t *testing.T) {
	for _, stage := range []string{"before", "body", "transport", "unmarshal", "after"} {
		for count := 1; count <= 4; count++ {
			sentinel := fmt.Errorf("failure %d", count)
			c := C()
			if stage == "before" {
				c.OnBeforeRequest(func(*Client, *Request) error { return sentinel })
			}
			c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
				if stage == "transport" {
					return nil, sentinel
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{"))}, nil
			})
			after := 0
			for i := 0; i < count; i++ {
				c.OnAfterResponse(func(_ *Client, resp *Response) error {
					after++
					if stage == "after" && i == 0 {
						return sentinel
					}
					return nil
				})
			}
			r := c.R()
			switch stage {
			case "body":
				r.SetBody(func() (io.ReadCloser, error) { return nil, sentinel })
			case "unmarshal":
				r.SetSuccessResult(new(int))
			}
			resp, err := r.Post("http://example.test")
			if err == nil || resp.Err != err || resp.Request != r {
				t.Fatalf("stage=%s count=%d err=%v", stage, count, err)
			}
			if stage != "unmarshal" && !errors.Is(err, sentinel) {
				t.Fatalf("stage=%s lost cause: %v", stage, err)
			}
			if stage == "before" || stage == "body" || stage == "transport" {
				if resp.Response != nil || resp.IsErrorState() || resp.IsSuccessState() || resp.GetHeader("X") != "" || resp.GetContentType() != "" || resp.GetStatusCode() != 0 || resp.ResultState() != UnknownState || resp.Into(new(int)) != err {
					t.Fatalf("invalid response on %s", stage)
				}
			}
			if stage != "before" && stage != "body" && after != count {
				t.Fatalf("stage=%s after=%d want=%d", stage, after, count)
			}
		}
	}
}

func TestHistoricalCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, delay := range []time.Duration{time.Nanosecond, time.Millisecond, time.Minute} {
			ctx, cancel := context.WithCancel(t.Context())
			calls := 0
			c := C()
			c.httpClient.Transport = HttpRoundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
			})
			start := time.Now()
			time.AfterFunc(delay, cancel)
			_, err := c.R().SetContext(ctx).SetRetryCount(3).SetRetryFixedInterval(time.Hour).
				SetRetryCondition(func(*Response, error) bool { return true }).Get("http://example.test")
			cancel()
			if !errors.Is(err, context.Canceled) || calls != 1 || time.Since(start) != delay {
				t.Fatalf("delay=%s elapsed=%s calls=%d err=%v", delay, time.Since(start), calls, err)
			}
			for n := 1; n < 4; n++ {
				r := c.R().SetRetryCount(n).SetRetryCondition(func(*Response, error) bool { return true })
				if r.shouldRetry(&Response{Request: r}, fmt.Errorf("wrapped: %w", context.Canceled)) {
					t.Fatalf("retry after cancel, budget=%d", n)
				}
			}
		}
	})
}
