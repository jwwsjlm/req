//go:build req_known_failures

package req

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestHistoricalParallelCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for workers := 1; workers <= 4; workers++ {
			pd := C().NewParallelDownload("http://example.test/file").SetConcurrency(workers).SetTempRootDir(t.TempDir())
			if err := pd.ensure(); err != nil {
				t.Fatal(err)
			}
			// Let the worker publish before the merger looks in taskMap on each turn.
			for i := 0; i <= workers; i++ {
				task := &downloadTask{index: i}
				done := make(chan struct{})
				go func() { pd.completeTask(task); close(done) }()
				synctest.Wait()
				if got := pd.popTask(i); got != task {
					t.Fatalf("workers=%d index=%d task=%v", workers, i, got)
				}
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Errorf("workers=%d segment=%d merged but worker still blocked on notification", workers, i)
					pd.stop()
					select {
					case <-done:
					case <-time.After(time.Second):
						t.Fatal("worker did not exit after stop")
					}
				}
			}
			pd.stop()
		}
	})
}

func TestHistoricalRetryCookies(t *testing.T) {
	for tries := 1; tries <= 3; tries++ {
		c := C().SetCommonCookies(&http.Cookie{Name: "shared", Value: "c"})
		calls := 0
		c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if got := r.Header.Get("Cookie"); got != "local=r; shared=c" {
				t.Errorf("budget=%d attempt=%d Cookie=%q", tries, calls, got)
			}
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		})
		_, err := c.R().SetCookies(&http.Cookie{Name: "local", Value: "r"}).SetRetryCount(tries).SetRetryFixedInterval(0).SetRetryCondition(func(*Response, error) bool { return true }).Get("http://example.test")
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
			r := newAutoDecodeReadCloser(io.NopCloser(strings.NewReader(wire)), T())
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
