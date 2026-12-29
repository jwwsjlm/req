package req

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestHistoricalRetryCookies(t *testing.T) {
	for tries := 1; tries <= 3; tries++ {
		c := C().SetCommonCookies(&http.Cookie{Name: "shared", Value: "c"}).
			SetCommonFormData(map[string]string{"k": "c"})
		calls := 0
		c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if got := r.Header.Get("Cookie"); got != "local=r; shared=c" {
				t.Errorf("budget=%d attempt=%d Cookie=%q", tries, calls, got)
			}
			defer r.Body.Close()
			if b, err := io.ReadAll(r.Body); err != nil || string(b) != "k=r&k=c" {
				t.Errorf("budget=%d attempt=%d form=%q err=%v", tries, calls, b, err)
			}
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		})
		_, err := c.R().SetCookies(&http.Cookie{Name: "local", Value: "r"}).SetFormData(map[string]string{"k": "r"}).
			SetRetryCount(tries).SetRetryFixedInterval(0).SetRetryCondition(func(*Response, error) bool { return true }).Post("http://example.test")
		if err != nil || calls != tries+1 {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	}
}

func TestHistoricalDecodeSplit(t *testing.T) {
	const meta = "<meta charset=gbk>"
	for _, tail := range []string{"", "x", "yz"} {
		for _, split := range []int{1, 2} {
			wire := meta + "\xd6\xd0" + tail
			cut := len(meta) + split
			r := newAutoDecodeReadCloser(io.NopCloser(io.MultiReader(strings.NewReader(wire[:cut]), strings.NewReader(wire[cut:]))), T())
			buf := make([]byte, len(meta)+split)
			n, err := r.Read(buf)
			if err != nil {
				t.Fatal(err)
			}
			rest, err := io.ReadAll(r)
			if got := string(buf[:n]) + string(rest); err != nil || got != meta+"中"+tail {
				t.Errorf("split=%d tail=%q got=%q err=%v", split, tail, got, err)
			}
		}
	}
}

func TestHistoricalKnownMultipartLength(t *testing.T) {
	for _, n := range []int{1, 512, 513} {
		c := C()
		c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			sent, err := io.Copy(io.Discard, r.Body)
			if err != nil || sent != r.ContentLength {
				t.Errorf("n=%d sent=%d ContentLength=%d err=%v", n, sent, r.ContentLength, err)
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})
		_, err := c.R().SetFileBytes("file", fmt.Sprint(n), bytes.Repeat([]byte("x"), n)).Post("http://example.test")
		if err != nil {
			t.Fatal(err)
		}
	}
}
