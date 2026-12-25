package req

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestHistoricalRetry(t *testing.T) {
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
