package http3

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"maps"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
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

func TestHistoricalQlog(t *testing.T) {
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
				frame, err := parseSettingsFrame(&countingByteReader{Reader: bytes.NewReader(payload)}, uint64(len(payload)), 0, &recorder)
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
	cert, err := tls.X509KeyPair(testcert.LocalhostCert, testcert.LocalhostKey)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	server := &h3.Server{TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Received", r.Header.Get("Accept-Encoding"))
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
	for _, n := range []int{0, 1, 15, 32} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			trace := &historicalTrace{created: make(chan qlog.FrameCreated, 1)}
			extras := map[uint64]uint64{}
			for i := 0; i < n; i++ {
				extras[uint64(0x100+i)] = uint64(64 + i)
			}
			tr := &Transport{
				Options:                &transport.Options{DisableCompression: n%2 == 0},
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
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil || string(data) != "/path" || resp.Request != req || resp.TLS == nil || resp.TLS.NegotiatedProtocol != "h3" || resp.ProtoMajor != 3 {
				t.Fatalf("response=%+v data=%q err=%v", resp, data, err)
			}
			if (resp.Header.Get("X-Received") == "") != tr.DisableCompression {
				t.Fatalf("encoding=%s disabled=%v", resp.Header.Get("X-Received"), tr.DisableCompression)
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
		})
	}
}
