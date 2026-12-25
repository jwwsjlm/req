package http2

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	public "github.com/jwwsjlm/req/v3/http2"
	"github.com/jwwsjlm/req/v3/internal/transport"
	"golang.org/x/net/http2/hpack"
)

func TestHistoricalH2(t *testing.T) {
	for _, size := range []uint32{4096, 8192, 65536, 131072} {
		tr := Transport{Options: &transport.Options{}, ConnectionFlow: size, Settings: []public.Setting{
			{ID: public.SettingHeaderTableSize, Val: size},
			{ID: public.SettingInitialWindowSize, Val: 2 * size},
			{ID: public.SettingMaxHeaderListSize, Val: size + 1},
		}}
		a, b := net.Pipe()
		go io.Copy(io.Discard, b)
		cc, err := tr.NewClientConn(a)
		if err != nil {
			b.Close()
			t.Fatal(err)
		}
		if cc.flow.available() != 65535 || cc.inflow.avail != 65535+int32(size) || cc.fr.MaxHeaderListSize != size+1 {
			t.Errorf("settings=%v out=%d in=%d headers=%d", tr.Settings, cc.flow.available(), cc.inflow.avail, cc.fr.MaxHeaderListSize)
		}
		var buf bytes.Buffer
		enc := hpack.NewEncoder(&buf)
		enc.SetMaxDynamicTableSizeLimit(size)
		enc.SetMaxDynamicTableSize(size)
		field := hpack.HeaderField{Name: "x-value", Value: "value"}
		if err := enc.WriteField(field); err != nil {
			t.Fatal(err)
		}
		fields, err := cc.fr.ReadMetaHeaders.DecodeFull(buf.Bytes())
		if err != nil || len(fields) != 1 || fields[0] != field {
			t.Errorf("table=%d fields=%v err=%v", size, fields, err)
		}
		b.Close()
		<-cc.readerDone
	}
	for n := 1; n < 10; n++ {
		payload := strings.Repeat("x", n)
		for _, cause := range []error{errClientConnGotGoAway, errClientConnUnusable, StreamError{StreamID: uint32(n*2 + 1), Code: ErrCodeRefusedStream}, io.ErrClosedPipe} {
			req, err := http.NewRequest("POST", "https://example.test", strings.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, req.Body)
			replay, err := shouldRetryRequest(req, cause)
			if cause == io.ErrClosedPipe {
				if replay != nil || err != cause {
					t.Fatalf("retried %v", cause)
				}
				continue
			}
			if err != nil || replay == req {
				t.Fatalf("cause=%v err=%v", cause, err)
			}
			got, err := io.ReadAll(replay.Body)
			replay.Body.Close()
			if err != nil || string(got) != payload {
				t.Fatalf("cause=%v got=%q err=%v", cause, got, err)
			}
			req.GetBody = nil
			if _, err := shouldRetryRequest(req, cause); (err == nil) != (cause == errClientConnUnusable) {
				t.Fatalf("one-shot cause=%v err=%v", cause, err)
			}
		}
	}
	cc := &ClientConn{streams: map[uint32]*clientStream{}}
	fr := &Framer{cc: cc}
	var wg sync.WaitGroup
	for id := uint32(1); id <= 31; id += 2 {
		wg.Go(func() {
			r := new(http.Request)
			cc.mu.Lock()
			cc.streams[id] = &clientStream{currentRequest: r}
			cc.mu.Unlock()
			if fr.currentRequest(id) != r {
				t.Errorf("wrong request for stream %d", id)
			}
			cc.mu.Lock()
			cc.streams[id].readAborted = true
			cc.mu.Unlock()
			if fr.currentRequest(id) != nil {
				t.Errorf("aborted request for stream %d", id)
			}
		})
	}
	wg.Wait()
}
