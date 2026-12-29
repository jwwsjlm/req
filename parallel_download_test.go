package req

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParallelDownloadClosesWorkersOnBadContentLength(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("unexpected body"))
	}))
	defer server.Close()

	root := t.TempDir()
	pd := C().
		NewParallelDownload(server.URL).
		SetTempRootDir(root).
		SetConcurrency(3)

	err := pd.Do()
	if err == nil || !strings.Contains(err.Error(), "bad content length") {
		t.Fatalf("expected bad content length error, got %v", err)
	}

	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
}

func TestParallelDownloadInvalidSegment(t *testing.T) {
	for _, tc := range []struct {
		status             int
		contentRange, body string
	}{
		{200, "", "abcd"},
		{416, "bytes */4", "xx"},
		{206, "bytes 0-1/4", "x"},
		{206, "bytes 0-1/4", "xyz"},
		{206, "bytes 1-2/4", "xy"},
		{206, "bytes 0-1/5", "xy"},
	} {
		dir := t.TempDir()
		out := filepath.Join(dir, "original")
		if err := os.WriteFile(out, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		c := C()
		c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == "HEAD" {
				return &http.Response{StatusCode: 200, ContentLength: 4, Body: http.NoBody}, nil
			}
			return &http.Response{
				StatusCode: tc.status, Header: http.Header{"Content-Range": {tc.contentRange}},
				ContentLength: -1, Body: io.NopCloser(strings.NewReader(tc.body)),
			}, nil
		})
		err := c.NewParallelDownload("http://example.test/file").SetTempRootDir(dir).
			SetConcurrency(2).SetSegmentSize(2).SetOutputFile(out).Do(t.Context())
		b, readErr := os.ReadFile(out)
		entries, dirErr := os.ReadDir(dir)
		if err == nil || readErr != nil || string(b) != "keep" || dirErr != nil || len(entries) != 1 {
			t.Fatalf("case=%+v err=%v existing output=%q readErr=%v entries=%v dirErr=%v", tc, err, b, readErr, entries, dirErr)
		}
	}
}

func TestParallelDownloadCancelsWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan struct{})
	want := errors.New("segment failed")
	var active atomic.Int32
	c := C()
	c.httpClient.Transport = HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "HEAD" {
			return &http.Response{StatusCode: 200, ContentLength: 50, Body: http.NoBody}, nil
		}
		active.Add(1)
		defer active.Add(-1)
		if r.Header.Get("Range") == "bytes=0-0" {
			<-started
			return nil, want
		}
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	dir := t.TempDir()
	err := c.NewParallelDownload("http://example.test/file").SetConcurrency(2).SetSegmentSize(1).
		SetTempRootDir(dir).SetOutput(io.Discard).Do(ctx)
	if !errors.Is(err, want) || ctx.Err() != nil || active.Load() != 0 {
		t.Fatalf("err=%v parent=%v active=%d", err, ctx.Err(), active.Load())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
}

func TestHistoricalParallelCompletion(t *testing.T) {
	const payload = "0123456789abcdefghijklmnopqrstuvwxyz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f", time.Time{}, strings.NewReader(payload))
	}))
	defer srv.Close()
	c := C()
	c.SetProxy(nil)
	defer c.CloseIdleConnections()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 1; i <= 4; i++ {
		wg.Go(func() {
			dest := filepath.Join(dir, fmt.Sprint(i))
			err := c.NewParallelDownload(srv.URL).SetConcurrency(i).SetSegmentSize(int64(i)).
				SetTempRootDir(dir).SetOutputFile(dest).Do(t.Context())
			b, readErr := os.ReadFile(dest)
			if err != nil || readErr != nil || string(b) != payload {
				t.Errorf("i=%d body=%q err=%v readErr=%v", i, b, err, readErr)
			}
		})
	}
	wg.Wait()
}

func TestHistoricalParallelRepresentation(t *testing.T) {
	const raw = "\xd6\xd0\xce\xc4"
	for _, change := range []bool{false, true} {
		for _, size := range []int64{1, 3, 4, 1<<63 - 1} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Accept-Encoding") != "identity" {
					t.Errorf("%s encoding=%q", r.Method, r.Header.Get("Accept-Encoding"))
				}
				if r.Method == "GET" && r.Header.Get("If-Range") != `"v1"` {
					t.Errorf("if-range=%q", r.Header.Get("If-Range"))
				}
				w.Header().Set("Content-Type", "text/plain; charset=gbk")
				w.Header().Set("Etag", `"v1"`)
				if change && r.Method == "GET" {
					w.Header().Set("Etag", `"v2"`)
				}
				http.ServeContent(w, r, "file", time.Time{}, strings.NewReader(raw))
			}))
			var out strings.Builder
			c := C().SetCommonHeader("Accept-Encoding", "gzip")
			err := c.NewParallelDownload(srv.URL).SetOutput(&out).SetTempRootDir(t.TempDir()).SetSegmentSize(size).Do(t.Context())
			c.CloseIdleConnections()
			srv.Close()
			if (err != nil) != change || change && out.Len() != 0 || !change && out.String() != raw {
				t.Fatalf("change=%t size=%d got=%x err=%v", change, size, out.String(), err)
			}
		}
	}
}
