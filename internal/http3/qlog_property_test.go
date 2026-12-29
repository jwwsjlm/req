package http3

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/jwwsjlm/req/v3/internal/testcert"
	"github.com/jwwsjlm/req/v3/internal/transport"
	"github.com/quic-go/quic-go"
	h3 "github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
	"github.com/quic-go/quic-go/quicvarint"
)

type historicalTrace struct {
	created          chan qlog.FrameCreated
	recorded, closed atomic.Int32
}

func (r *historicalTrace) AddProducer() qlogwriter.Recorder { return r }
func (r *historicalTrace) SupportsSchemas(string) bool      { return true }
func (r *historicalTrace) Close() error                     { r.closed.Add(1); return nil }
func (r *historicalTrace) RecordEvent(e qlogwriter.Event) {
	r.recorded.Add(1)
	if f, ok := e.(qlog.FrameCreated); ok {
		if _, ok := f.Frame.Frame.(qlog.SettingsFrame); ok {
			r.created <- f
		}
	}
}

type parsedFrames struct {
	settingsRecorder
	events  []qlog.FrameParsed
	created []qlog.FrameCreated
}

func (r *parsedFrames) RecordEvent(e qlogwriter.Event) {
	switch f := e.(type) {
	case qlog.FrameParsed:
		r.events = append(r.events, f)
	case qlog.FrameCreated:
		r.created = append(r.created, f)
	}
}

func TestHistoricalQlog(t *testing.T) {
	t.Run("frame-length", func(t *testing.T) {
		maxLen := uint64(quicvarint.Max)
		var large parsedFrames
		p := frameParser{r: bytes.NewReader(quicvarint.Append([]byte{0}, maxLen))}
		if _, err := p.ParseNext(&large); err != nil || len(large.events) != 1 {
			t.Fatalf("DATA events=%d err=%v", len(large.events), err)
		}
		want := qlog.RawInfo{Length: int(maxLen) + 9, PayloadLength: int(maxLen)}
		if got := large.events[0].Raw; strconv.IntSize == 32 && got.HasValues() || strconv.IntSize == 64 && got != want {
			t.Errorf("large DATA got %+v want %+v", got, want)
		}
		for _, typ := range []byte{0, 3, 4, 5, 7, 13, 33} {
			for _, width := range []int{1, 2} {
				payload := []byte{8, 1}
				if typ == 7 {
					payload = []byte{4}
				}
				header := []byte{typ, byte(len(payload))}
				if width == 2 {
					header = []byte{64, typ, 64, byte(len(payload))}
				}
				wire := append(header, payload...)
				var rec parsedFrames
				p := frameParser{r: bytes.NewReader(wire), streamID: 3}
				_, err := p.ParseNext(&rec)
				skipped := typ == 3 || typ == 5 || typ == 13 || typ == 33
				if skipped && err != io.EOF || !skipped && err != nil || len(rec.events) != 1 {
					t.Fatalf("wire=%x events=%d err=%v", wire, len(rec.events), err)
				}
				e := rec.events[0]
				if e.StreamID != 3 || e.Raw.Length != len(wire) || e.Raw.PayloadLength != len(payload) {
					t.Errorf("wire=%x stream=%v raw=%+v", wire, e.StreamID, e.Raw)
				}
			}
		}
	})
	flags := []any{int64(-1), int64(0), int64(1)}
	if _, legacy := any(qlog.SettingsFrame{}.Datagram).(*bool); legacy {
		flags = []any{(*bool)(nil), new(false), new(true)}
	}
	for _, size := range []int64{-1, 0, 63, 64, 16383, 16384, 1 << 30} {
		for d := -1; d <= 1; d++ {
			for c := -1; c <= 1; c++ {
				payload := quicvarint.Append(nil, 0x40)
				payload = quicvarint.Append(payload, 123)
				for _, s := range []struct {
					id    uint64
					value int64
				}{{6, size}, {8, int64(c)}, {0x33, int64(d)}} {
					if s.value >= 0 {
						payload = quicvarint.Append(payload, s.id)
						payload = quicvarint.Append(payload, uint64(s.value))
					}
				}
				var recorder settingsRecorder
				p := frameParser{r: bytes.NewReader(payload)}
				frame, err := p.parseSettingsFrame(uint64(len(payload)), &recorder)
				if err != nil {
					t.Fatal(err)
				}
				frame.Other[0x40] = 456
				got := recorder.frame
				if got.MaxFieldSectionSize != size || got.Other[0x40] != 123 || !reflect.DeepEqual(got.Datagram, flags[d+1]) || !reflect.DeepEqual(got.ExtendedConnect, flags[c+1]) {
					t.Fatalf("payload=%x settings=%+v", payload, got)
				}
			}
		}
	}
	synctest.Test(t, func(t *testing.T) {
		for _, workers := range []int{1, 2, 8, 32} {
			ctx, cancel := context.WithCancel(t.Context())
			trace := new(historicalTrace)
			rec := newQlogRecorder(ctx, trace)
			rec.RecordEvent(qlog.FrameParsed{})
			var wg sync.WaitGroup
			for range workers {
				wg.Go(func() { rec.RecordEvent(qlog.FrameParsed{}) })
			}
			cancel()
			synctest.Wait()
			wg.Wait()
			if trace.closed.Load() != 1 {
				t.Fatalf("workers=%d cancel did not close producer exactly once", workers)
			}
			seen := trace.recorded.Load()
			for range workers {
				wg.Go(func() { rec.RecordEvent(qlog.FrameParsed{}); rec.Close() })
			}
			wg.Wait()
			if trace.closed.Load() != 1 || seen < 1 || seen > int32(1+workers) || trace.recorded.Load() != seen {
				t.Fatalf("workers=%d recorded=%d closed=%d", workers, trace.recorded.Load(), trace.closed.Load())
			}
		}
	})
}

func TestHistoricalH3(t *testing.T) {
	t.Run("ipv4", func(t *testing.T) { checkH3(t, "udp4", "127.0.0.1:0") })
	t.Run("ipv6", func(t *testing.T) { checkH3(t, "udp6", "[::1]:0") })
}

type uploadBody struct {
	io.Reader
	closed atomic.Int32
}

func (b *uploadBody) Close() error { b.closed.Add(1); return nil }

func checkH3(t *testing.T, network, addr string) {
	cert, err := tls.X509KeyPair(testcert.LocalhostCert, testcert.LocalhostKey)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket(network, addr)
	if err != nil && network == "udp6" {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	server := &h3.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				return
			}
			if r.URL.Path == "/reject" {
				str := w.(h3.HTTPStreamer).HTTPStream()
				str.CancelWrite(quic.StreamErrorCode(h3.ErrCodeRequestRejected))
				str.CancelRead(quic.StreamErrorCode(h3.ErrCodeRequestRejected))
				return
			}
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == "HEAD" || r.URL.Path == "/cached" {
			w.Header().Set("Content-Length", "73")
			w.Header().Set("Content-Encoding", "gzip")
			if r.URL.Path == "/cached" {
				w.WriteHeader(http.StatusNotModified)
			}
			return
		}
		w.Header().Set("X-Received", r.Header.Get("Accept-Encoding"))
		if r.Header.Get("Accept-Encoding") == "gzip" {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			io.WriteString(z, r.URL.Path)
			z.Close()
			return
		}
		io.WriteString(w, r.URL.Path)
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(socket) }()
	defer func() {
		server.Close()
		if err := <-done; err != nil && err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	t.Run("replay", func(t *testing.T) {
		for _, mode := range []string{"once", "factory-error", "retry", "miss"} {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			tr := &Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
			body := &uploadBody{Reader: bytes.NewBufferString("abc")}
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://"+socket.LocalAddr().String()+"/reject", body)
			if err := tr.AddConn(ctx, req.URL.Host); err != nil {
				t.Fatal(err)
			}
			fail := errors.New("factory")
			replay := &uploadBody{Reader: bytes.NewBufferString("abc")}
			calls := 0
			if mode != "once" {
				req.GetBody = func() (io.ReadCloser, error) {
					calls++
					if mode == "factory-error" {
						return nil, fail
					}
					if mode == "miss" {
						tr.CloseIdleConnections()
					}
					return replay, nil
				}
			}
			_, err := tr.RoundTripOnlyCachedConn(req)
			tr.Close()
			cancel()
			var h3err *Error
			rejected := errors.As(err, &h3err) && h3err.ErrorCode == ErrCodeRequestRejected
			if body.closed.Load() != 1 || calls > 1 || (calls == 0) != (mode == "once") ||
				(mode == "factory-error") != errors.Is(err, fail) || (mode == "miss") != (err == ErrNoCachedConn) ||
				(mode == "once" || mode == "retry") != rejected || (mode == "retry" || mode == "miss") != (replay.closed.Load() == 1) {
				t.Errorf("mode=%s calls=%d closes=%d/%d err=%v", mode, calls, body.closed.Load(), replay.closed.Load(), err)
			}
		}
	})
	t.Run("goaway", func(t *testing.T) {
		for _, gap := range []int{0, 1, 4} {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			tr := &Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
			addr := socket.LocalAddr().String()
			if err := tr.AddConn(ctx, addr); err != nil {
				t.Fatal(err)
			}
			cc := tr.clients[addr].clientConn
			first, err := cc.OpenRequestStream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Model other callers that allocated streams but have not published them yet.
			for range gap {
				if _, err := cc.conn.OpenStreamSync(ctx); err != nil {
					t.Fatal(err)
				}
			}
			cc.conn.streamMx.Lock()
			cc.conn.maxStreamID = first.StreamID() + 4*quic.StreamID(gap+1)
			cc.conn.streamMx.Unlock()
			str, err := cc.OpenRequestStream(ctx)
			cc.conn.streamMx.Lock()
			n := len(cc.conn.streams)
			cc.conn.streamMx.Unlock()
			if str != nil || !errors.Is(err, errGoAway) || n != 1 {
				t.Errorf("gap=%d admitted=%t err=%v tracked=%d", gap, str != nil, err, n)
			}
			tr.Close()
			cancel()
		}
	})
	t.Run("retire", func(t *testing.T) {
		tr := &Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
		defer tr.Close()
		req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://"+socket.LocalAddr().String()+"/keep", nil)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		conn := tr.clients[req.URL.Host].conn
		tr.CloseWhenIdle()
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(data) != "/keep" {
			t.Fatalf("interrupted response %q: %v", data, err)
		}
		if conn.Context().Err() == nil {
			t.Error("retained QUIC connection after last response")
		}
	})
	t.Run("upload", func(t *testing.T) {
		tr := &Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
		defer tr.Close()
		fail := errors.New("upload stopped")
		for _, mode := range []string{"trace", "read", "header", "success"} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			body := &uploadBody{Reader: bytes.NewBufferString("ok")}
			req, err := http.NewRequestWithContext(ctx, "POST", "https://"+socket.LocalAddr().String(), body)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "trace":
				if _, err := tr.RoundTripOnlyCachedConn(req); err != ErrNoCachedConn || body.closed.Load() != 0 {
					t.Fatalf("cache miss err=%v closes=%d", err, body.closed.Load())
				}
				req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
					Got1xxResponse: func(code int, _ textproto.MIMEHeader) error { return fail },
				}))
			case "read":
				body.Reader = iotest.ErrReader(fail)
			case "header":
				req.Host = "bad host"
			}
			resp, err := tr.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
			cancel()
			if (mode == "success") != (err == nil) || (mode == "trace" || mode == "read") && !errors.Is(err, fail) ||
				errors.Is(err, context.DeadlineExceeded) || body.closed.Load() != 1 || len(tr.clients) != 1 {
				t.Errorf("%s err=%v closes=%d cached=%d", mode, err, body.closed.Load(), len(tr.clients))
			}
		}
	})
	for _, n := range []int{0, 1, 15, 32} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			trace := &historicalTrace{created: make(chan qlog.FrameCreated, 1)}
			extras := map[uint64]uint64{}
			for i := 0; i < n; i++ {
				extras[uint64(0x100+i)] = uint64(64 + i)
			}
			tr := &Transport{
				Options:                &transport.Options{AutoDecompression: n > 1, DisableCompression: n%2 == 0},
				TLSClientConfig:        &tls.Config{InsecureSkipVerify: true},
				MaxResponseHeaderBytes: 16384 + n, AdditionalSettings: extras, EnableExtendedConnect: n > 1, EnableDatagrams: n%2 != 0,
				QUICConfig: &quic.Config{EnableDatagrams: true, Tracer: func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace { return trace }},
			}
			defer tr.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "GET", "https://"+socket.LocalAddr().String()+"/path", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tr.RoundTripOnlyCachedConn(req); err != ErrNoCachedConn || len(tr.clients) != 0 {
				t.Errorf("empty cache probe started a dial, err=%v", err)
			}
			if n >= 15 {
				if err := tr.AddConn(ctx, req.URL.Host); err != nil {
					t.Fatal(err)
				}
			}
			resp, err := tr.RoundTripOpt(req, RoundTripOpt{OnlyCachedConn: n >= 15})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Body == nil {
				t.Fatal("received nil response body")
			}
			defer resp.Body.Close()
			tr.CloseIdleConnections()
			if len(tr.clients) != 1 {
				t.Fatal("connection carrying an unread response was evicted")
			}
			data, err := io.ReadAll(resp.Body)
			if err != nil || string(data) != "/path" || resp.Request != req || resp.TLS == nil || resp.TLS.NegotiatedProtocol != "h3" || resp.ProtoMajor != 3 {
				t.Fatalf("response=%+v data=%q err=%v", resp, data, err)
			}
			if (resp.Header.Get("X-Received") == "") != tr.Options.DisableCompression || resp.Uncompressed == tr.Options.DisableCompression {
				t.Fatalf("encoding=%s disabled=%v uncompressed=%v", resp.Header.Get("X-Received"), tr.Options.DisableCompression, resp.Uncompressed)
			}
			for _, method := range []string{"HEAD", "GET"} {
				req.Method = method
				if method == "GET" {
					req.URL.Path = "/cached"
				}
				r, err := tr.RoundTripOnlyCachedConn(req)
				if err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(r.Body)
				r.Body.Close()
				if len(b) != 0 || err != nil || r.Uncompressed || method == "HEAD" && r.ContentLength != 73 {
					t.Fatalf("%s len=%d body=%q decompressed=%t err=%v", method, r.ContentLength, b, r.Uncompressed, err)
				}
			}
			conn := tr.clients[req.URL.Host].conn
			tr.CloseIdleConnections()
			if len(tr.clients) != 0 || conn.Context().Err() == nil {
				t.Fatal("idle QUIC connection was retained")
			}
			select {
			case e := <-trace.created:
				got := e.Frame.Frame.(qlog.SettingsFrame)
				// Count actual SETTINGS bytes independently of settingsFrame.payloadLen.
				payload := 1 + quicvarint.Len(uint64(tr.MaxResponseHeaderBytes))
				if tr.EnableDatagrams {
					payload += 2
				}
				if tr.EnableExtendedConnect {
					payload += 2
				}
				for k, v := range extras {
					payload += quicvarint.Len(k) + quicvarint.Len(v)
				}
				if e.Raw.PayloadLength != payload || e.Raw.Length != 1+quicvarint.Len(uint64(payload))+payload || got.MaxFieldSectionSize != int64(tr.MaxResponseHeaderBytes) || !maps.Equal(got.Other, extras) {
					t.Fatalf("n=%d raw=%+v settings=%+v want payload=%d", n, e.Raw, got, payload)
				}
			case <-ctx.Done():
				t.Fatal("missing SETTINGS event")
			}
			if err := tr.AddConn(ctx, req.URL.Host); err != nil {
				t.Fatal("cannot dial after CloseIdleConnections", err)
			}
		})
	}
}
