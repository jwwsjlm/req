package http2

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	public "github.com/jwwsjlm/req/v3/http2"
	"github.com/jwwsjlm/req/v3/internal/header"
	"github.com/jwwsjlm/req/v3/internal/transport"
	wire "golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

type trackedH2Body struct {
	io.Reader
	closes int
	block  chan struct{}
}

func (b *trackedH2Body) Close() error {
	b.closes++
	if b.block != nil {
		<-b.block
	}
	return nil
}

func TestHistoricalH2Dial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		failed := errors.New("dial failed")
		dials := 0
		tr := &Transport{Options: &transport.Options{DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			dials++
			<-release
			return nil, failed
		}}}
		pool := tr.connPool().(*clientConnPool)
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GetConn: func(string) {
			if !pool.mu.TryLock() {
				t.Error("GetConn called under pool lock")
				return
			}
			pool.mu.Unlock()
		}})
		for _, count := range []int{1, 4, 16} {
			body := &trackedH2Body{Reader: strings.NewReader("x")}
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://example.test/", body)
			if _, err := tr.RoundTripOnlyCachedConn(req); err != ErrNoCachedConn || body.closes != 0 {
				t.Fatal("cache miss consumed body", err, body.closes)
			}
			primary := make(chan error, 1)
			go func() { _, err := tr.RoundTrip(req); primary <- err }()
			synctest.Wait()
			ctx, cancel := context.WithCancel(t.Context())
			results := make(chan error, count)
			for range count {
				r, _ := http.NewRequestWithContext(ctx, "GET", req.URL.String(), nil)
				go func() { _, err := tr.RoundTrip(r); results <- err }()
			}
			synctest.Wait()
			cancel()
			synctest.Wait()
			if len(results) != count || len(primary) != 0 || dials != 1 {
				t.Errorf("canceled %d/%d waiters, primary=%d dials=%d", len(results), count, len(primary), dials)
			}
			close(release)
			for range count {
				if err := <-results; err != context.Canceled {
					t.Errorf("waiting request got %v", err)
				}
			}
			if err := <-primary; err != failed || body.closes != 1 {
				t.Errorf("dial error=%v body closes=%d", err, body.closes)
			}
			release, dials = make(chan struct{}), 0
		}
	})
}

func TestHistoricalH2ReservationLoss(t *testing.T) {
	for _, cached := range []bool{false, true} {
		for _, n := range []int{1, 17, 513} {
			body := &trackedH2Body{Reader: strings.NewReader(strings.Repeat("x", n))}
			fail := errors.New("next dial")
			tr := &Transport{Options: &transport.Options{DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
				if body.closes != 0 {
					t.Error("retry got an already closed request body")
				}
				return nil, fail
			}}}
			cc := &ClientConn{t: tr, nextStreamID: 1, reqHeaderMu: make(chan struct{}, 1), maxConcurrentStreams: 1}
			const addr = "example.test:443"
			key := addr
			if cached {
				key += "\x00https://proxy.test"
			}
			tr.connPool().(*clientConnPool).addConnLocked(key, cc)
			ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GetConn: func(got string) {
				if got != addr {
					t.Errorf("trace reports pool key %q", got)
				}
			}, GotConn: func(httptrace.GotConnInfo) {
				cc.mu.Lock()
				cc.closed = true
				cc.mu.Unlock()
			}})
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://example.test/", body)
			if cached {
				if _, err := tr.RoundTripOnConn(req, key); err != ErrNoCachedConn || body.closes != 0 {
					t.Errorf("cached err=%v closes=%d", err, body.closes)
				}
				body.Close()
			} else if _, err := tr.RoundTrip(req); err != fail {
				t.Errorf("retry err=%v", err)
			}
			if body.closes != 1 || cc.streamsReserved != 0 || body.Reader.(*strings.Reader).Len() != n {
				t.Errorf("n=%d closes=%d reserved=%d", n, body.closes, cc.streamsReserved)
			}
		}
	}
}

func TestHistoricalH2AbortClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, n := range []int{0, 1, 513} {
			client, peer := net.Pipe()
			go io.Copy(io.Discard, peer)
			tr := &Transport{Options: &transport.Options{}}
			cc, err := tr.NewClientConn(client)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			body := &trackedH2Body{Reader: strings.NewReader(strings.Repeat("x", n)), block: make(chan struct{})}
			req, _ := http.NewRequestWithContext(ctx, "POST", "https://example.test", body)
			done := make(chan error, 1)
			go func() { _, err := cc.RoundTrip(req); done <- err }()
			synctest.Wait()
			cc.Close()
			synctest.Wait()
			cancel()
			synctest.Wait()
			if len(done) != 0 || body.closes != 1 {
				t.Errorf("n=%d returned before Close finished: results=%d closes=%d", n, len(done), body.closes)
			}
			close(body.block)
			if err := <-done; err == nil || body.closes != 1 {
				t.Errorf("n=%d err=%v closes=%d", n, err, body.closes)
			}
			peer.Close()
		}
	})
}

func TestHistoricalH2AddConn(t *testing.T) {
	for _, n := range []int{1, 3, 8} {
		tr := &Transport{Options: &transport.Options{}}
		p := tr.connPool().(*clientConnPool)
		const key = "example.test:443"
		for range n {
			c, peer := net.Pipe()
			peer.Close()
			used, err := tr.AddConn(c, key)
			c.Close()
			if used || err == nil || len(p.conns[key]) != 0 || len(p.addConnCalls) != 0 {
				t.Fatalf("cached broken connection: used=%t err=%v", used, err)
			}
		}
	}
}

func TestHistoricalH2SharedDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, peer := net.Pipe()
		defer peer.Close()
		go io.Copy(io.Discard, peer)
		dials := 0
		tr := &Transport{Options: &transport.Options{DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dials++
			if dials == 1 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return client, nil
		}}}
		p := tr.connPool().(*clientConnPool)
		ctx, cancel := context.WithCancel(t.Context())
		const key = "example.test:443"
		call := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)
			go func() {
				req, _ := http.NewRequestWithContext(ctx, "GET", "https://example.test", nil)
				cc, err := p.GetClientConn(req, key, true)
				if err == nil {
					p.mu.Lock()
					if len(p.conns[key]) != 1 || p.conns[key][0] != cc {
						t.Error("dial completed before pool publication")
					}
					p.mu.Unlock()
					cc.mu.Lock()
					cc.decrStreamReservationsLocked()
					cc.mu.Unlock()
				}
				done <- err
			}()
			synctest.Wait()
			return done
		}
		first, next := call(ctx), call(t.Context())
		cancel()
		if err := <-first; err != context.Canceled {
			t.Error(err)
		}
		if err := <-next; err != nil || dials != 2 {
			t.Fatalf("retry err=%v dials=%d", err, dials)
		}
		p.CloseIdleConnections()
	})
}

type slowH2Conn struct {
	net.Conn
	block chan struct{}
}

func (c slowH2Conn) Close() error { <-c.block; return nil }

func TestHistoricalH2Close(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, mode := range []string{"request", "idle", "goaway"} {
			tr := &Transport{Options: &transport.Options{}}
			p := tr.connPool().(*clientConnPool)
			release := make(chan struct{})
			cc := &ClientConn{t: tr, tconn: slowH2Conn{block: release}, reqHeaderMu: make(chan struct{}, 1), nextStreamID: 1}
			p.addConnLocked("addr", cc)
			body := &trackedH2Body{Reader: strings.NewReader("x"), block: release}
			req, _ := http.NewRequest("POST", "https://example.test", body)
			done := make(chan struct{})
			go func() {
				defer close(done)
				switch mode {
				case "request":
					if _, err := cc.RoundTrip(req); err != errClientConnUnusable {
						t.Error(err)
					}
				case "idle":
					p.CloseIdleConnections()
				case "goaway":
					rl := clientConnReadLoop{cc: cc}
					var b bytes.Buffer
					f := wire.NewFramer(&b, &b)
					f.WriteGoAway(0, wire.ErrCodeNo, nil)
					frame, _ := f.ReadFrame()
					rl.processGoAway(frame.(*wire.GoAwayFrame))
				}
			}()
			synctest.Wait()
			for _, mu := range []*sync.Mutex{&cc.mu, &p.mu} {
				if mu.TryLock() {
					mu.Unlock()
				} else {
					t.Error(mode, "Close held a lock")
				}
			}
			select {
			case <-done:
				t.Error(mode, "returned before close")
			default:
			}
			close(release)
			<-done
			if mode == "request" && body.closes != 1 || mode != "request" && !cc.closed {
				t.Errorf("%s body closes=%d closed=%v", mode, body.closes, cc.closed)
			}
		}
	})
}

func TestHistoricalH2Response(t *testing.T) {
	for _, status := range []string{"", "99", "099", "+99", "200", "204", "304", "599", "1000"} {
		for _, lengths := range [][]string{nil, {"2"}, {"2", "2"}, {"2", "3"}, {""}, {"-1"}} {
			for _, head := range []bool{false, true} {
				f := &wire.MetaHeadersFrame{HeadersFrame: &wire.HeadersFrame{FrameHeader: wire.FrameHeader{Flags: wire.FlagHeadersEndStream}}}
				f.Fields = append(f.Fields, hpack.HeaderField{Name: ":status", Value: status})
				for _, n := range lengths {
					f.Fields = append(f.Fields, hpack.HeaderField{Name: "content-length", Value: n})
				}
				res, err := new(clientConnReadLoop).handleResponse(&clientStream{isHead: head}, f)
				code, _ := strconv.Atoi(status)
				valid := code >= 100 && code <= 999 && (len(lengths) == 0 || lengths[0] == "2" && lengths[len(lengths)-1] == "2")
				if (err == nil) != valid {
					t.Errorf("status=%s lengths=%q head=%v err=%v", status, lengths, head, err)
				} else if valid {
					var want error
					if !head && code != 204 && code != 304 && len(lengths) > 0 {
						want = io.ErrUnexpectedEOF
					}
					if _, err := io.ReadAll(res.Body); err != want || len(lengths) > 0 && res.ContentLength != 2 {
						t.Errorf("status=%s lengths=%q head=%v len=%d err=%v", status, lengths, head, res.ContentLength, err)
					}
				}
			}
		}
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if n, err := noBody.Read(make([]byte, 1)); n != 0 || err != io.EOF || noBody.Close() != nil {
				t.Errorf("empty body read %d, %v", n, err)
			}
		})
	}
	wg.Wait()
}

func TestHistoricalH2(t *testing.T) {
	for _, size := range []uint32{512, 4096, 8192, 65536, 131072} {
		tr := Transport{Options: &transport.Options{}, ConnectionFlow: size, Settings: []public.Setting{
			{ID: public.SettingHeaderTableSize, Val: size},
			{ID: public.SettingInitialWindowSize, Val: 2 * size},
			{ID: public.SettingMaxFrameSize, Val: 32768},
			{ID: public.SettingMaxHeaderListSize, Val: size + 1},
		}}
		tr.HeaderPriority = public.PriorityParam{StreamDep: 3, Weight: uint8(size / 4096), Exclusive: size > 8192}
		tr.PriorityFrames = []public.PriorityFrame{{StreamID: 5, PriorityParam: tr.HeaderPriority}, {StreamID: 2}}
		a, b := net.Pipe()
		var raw bytes.Buffer
		done := make(chan struct{})
		go func() { io.Copy(&raw, b); close(done) }()
		cc, err := tr.NewClientConn(a)
		if err != nil {
			b.Close()
			t.Fatal(err)
		}
		if cc.flow.available() != 65535 || cc.inflow.avail != 65535+int32(size) || cc.fr.MaxHeaderListSize != size+1 {
			t.Errorf("settings=%v out=%d in=%d headers=%d", tr.Settings, cc.flow.available(), cc.inflow.avail, cc.fr.MaxHeaderListSize)
		}
		cs := &clientStream{cc: cc}
		cc.mu.Lock()
		cc.addStreamLocked(cs)
		if cs.ID != 7 || cs.inflow.avail != int32(2*size) || cs.flow.n != initialWindowSize || cc.maxFrameSize != 16384 {
			t.Errorf("size=%d in=%d out=%d send frame size=%d", size, cs.inflow.avail, cs.flow.n, cc.maxFrameSize)
		}
		delete(cc.streams, cs.ID)
		cc.mu.Unlock()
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
		if err := cc.writeHeaders(7, true, 3, []byte("fragment")); err != nil {
			t.Error(err)
		}
		b.Close()
		<-cc.readerDone
		<-done
		if string(raw.Next(len(wire.ClientPreface))) != wire.ClientPreface {
			t.Fatal("invalid preface")
		}
		fr := wire.NewFramer(nil, &raw)
		read := func() wire.Frame {
			f, err := fr.ReadFrame()
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		settings := read().(*wire.SettingsFrame)
		if settings.NumSettings() != len(tr.Settings) {
			t.Fatal("missing settings")
		}
		for i, want := range tr.Settings {
			if got := settings.Setting(i); uint16(got.ID) != uint16(want.ID) || got.Val != want.Val {
				t.Fatalf("setting %d = %v want %v", i, got, want)
			}
		}
		window := read().(*wire.WindowUpdateFrame)
		if window.StreamID != 0 || window.Increment != size {
			t.Fatal("incorrect connection window")
		}
		p := read().(*wire.PriorityFrame)
		if read().(*wire.PriorityFrame).StreamID != 2 {
			t.Fatal("priority order changed")
		}
		h := read().(*wire.HeadersFrame)
		if p.StreamID != 5 || p.StreamDep != 3 || p.Exclusive != tr.HeaderPriority.Exclusive || p.Weight != tr.HeaderPriority.Weight || h.Priority != p.PriorityParam || !h.StreamEnded() || h.HeadersEnded() || h.StreamID != 7 {
			t.Fatalf("priority=%+v headers=%+v", p, h)
		}
		block := string(h.HeaderBlockFragment())
		for raw.Len() != 0 {
			f := read().(*wire.ContinuationFrame)
			if f.StreamID != 7 || f.HeadersEnded() != (raw.Len() == 0) {
				t.Fatalf("invalid continuation %v", f)
			}
			block += string(f.HeaderBlockFragment())
		}
		if block != "fragment" || tr.MaxHeaderListSize != 0 {
			t.Errorf("block=%q shared header limit changed to %d", block, tr.MaxHeaderListSize)
		}
	}
	for n := 1; n < 10; n++ {
		payload := strings.Repeat("x", n)
		for _, cause := range []error{errClientConnGotGoAway, errClientConnUnusable, wire.StreamError{StreamID: uint32(n*2 + 1), Code: wire.ErrCodeRefusedStream}, io.ErrClosedPipe} {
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
	rl := clientConnReadLoop{cc: cc}
	var wg sync.WaitGroup
	for id := uint32(1); id <= 31; id += 2 {
		wg.Go(func() {
			cs := &clientStream{ID: id}
			cc.mu.Lock()
			cc.streams[id] = cs
			cc.mu.Unlock()
			if rl.streamByID(id) != cs {
				t.Errorf("wrong request for stream %d", id)
			}
			cc.mu.Lock()
			cc.streams[id].readAborted = true
			cc.mu.Unlock()
			if rl.streamByID(id) != nil {
				t.Errorf("aborted request for stream %d", id)
			}
		})
	}
	wg.Wait()
}

func TestHistoricalH2StreamIDs(t *testing.T) {
	for _, first := range []uint32{0, 2, 3, math.MaxInt32 - 2, math.MaxInt32 - 1, math.MaxInt32, math.MaxUint32} {
		for _, single := range []bool{false, true} {
			tr := &Transport{Options: &transport.Options{DisableKeepAlives: single}, InitialStreamID: first}
			a, b := net.Pipe()
			go io.Copy(io.Discard, b)
			cc, err := tr.NewClientConn(a)
			if err != nil {
				b.Close()
				t.Fatal(err)
			}
			id := tr.initialStreamID()
			limit := min(4, 1+int((math.MaxInt32-id)/2))
			if single {
				limit = 1
			}
			for i := 0; i < 4; i++ {
				if ok := cc.ReserveNewRequest(); ok != (i < limit) {
					t.Errorf("first=%d single=%t reservation=%d got %t", first, single, i, ok)
					break
				}
			}
			cc.mu.Lock()
			for i := range limit {
				cc.decrStreamReservationsLocked()
				cs := &clientStream{cc: cc}
				if err := cc.awaitOpenSlotForStreamLocked(cs); err != nil {
					t.Errorf("first=%d single=%t stream=%d err=%v", first, single, i, err)
					break
				}
				cc.addStreamLocked(cs)
				if cs.ID != id+2*uint32(i) || cs.ID%2 != 1 || cs.ID > math.MaxInt32 {
					t.Errorf("first=%d stream=%d id=%d", first, i, cs.ID)
				}
			}
			clear(cc.streams)
			cc.mu.Unlock()
			if limit < 4 && cc.CanTakeNewRequest() {
				t.Errorf("exhausted connection available: first=%d single=%t", first, single)
			}
			b.Close()
			<-cc.readerDone
		}
	}
}

func TestH2FlowBounds(t *testing.T) {
	for _, size := range []int{1, 16384, 65536, 1 << 20} {
		for _, n := range []int64{-1, 0, 1, 511, 16384, math.MaxInt32, math.MaxInt64} {
			cs := clientStream{reqBodyContentLength: n}
			want := min(size, 512<<10)
			if n >= 0 && n < int64(want) {
				want = int(n) + 1
			}
			if got := cs.frameScratchBufferLen(size); got != want {
				t.Errorf("size=%d length=%d buffer=%d want=%d", size, n, got, want)
			}
		}
	}
	for _, tr := range []*Transport{
		{PriorityFrames: []public.PriorityFrame{{StreamID: 0}}},
		{PriorityFrames: []public.PriorityFrame{{StreamID: math.MaxUint32}}},
		{PriorityFrames: []public.PriorityFrame{{StreamID: 1, PriorityParam: public.PriorityParam{StreamDep: 1}}}},
		{HeaderPriority: public.PriorityParam{StreamDep: math.MaxUint32}},
		{ConnectionFlow: math.MaxInt32 - initialWindowSize + 1},
		{ConnectionFlow: math.MaxUint32},
		{Settings: []public.Setting{{ID: public.SettingInitialWindowSize, Val: 1 << 31}}},
		{Settings: []public.Setting{{ID: public.SettingMaxFrameSize, Val: 0}}},
		{Settings: []public.Setting{{ID: public.SettingMaxFrameSize, Val: 1 << 24}}},
	} {
		tr.Options = &transport.Options{}
		a, b := net.Pipe()
		go io.Copy(io.Discard, b)
		cc, err := tr.NewClientConn(a)
		b.Close()
		if err == nil {
			<-cc.readerDone
			t.Errorf("accepted flow %d settings %v", tr.ConnectionFlow, tr.Settings)
		}
	}
	for _, s := range []wire.Setting{
		{ID: wire.SettingMaxFrameSize, Val: 0},
		{ID: wire.SettingMaxFrameSize, Val: 1 << 24},
		{ID: wire.SettingInitialWindowSize, Val: initialWindowSize + 1},
	} {
		var buf bytes.Buffer
		fr := wire.NewFramer(&buf, &buf)
		if err := fr.WriteSettings(s); err != nil {
			t.Fatal(err)
		}
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		cs := &clientStream{flow: outflow{n: math.MaxInt32}}
		cc := &ClientConn{initialWindowSize: initialWindowSize, streams: map[uint32]*clientStream{1: cs}}
		cc.cond = sync.NewCond(&cc.mu)
		rl := clientConnReadLoop{cc: cc}
		if err := rl.processSettingsNoWrite(f.(*wire.SettingsFrame)); err == nil {
			t.Errorf("accepted %v on full window", s)
		}
	}
}

func TestHistoricalH2RequestFields(t *testing.T) {
	for _, host := range []string{"bad host", "host\n", "a/b"} {
		req, _ := http.NewRequest("GET", "https://example.test/", nil)
		req.Host = host
		cc := &ClientConn{peerMaxHeaderListSize: math.MaxUint64}
		if _, err := cc.encodeHeaders(req, false, "", nil); err == nil || cc.hbuf.Len() != 0 {
			t.Errorf("encoded invalid host %q", host)
		}
	}
	for _, method := range []string{"", "GET", "POST", "CONNECT"} {
		for _, order := range [][]string{nil, {"cookie", "user-agent", "x-test"}} {
			req, _ := http.NewRequest("GET", "https://example.test/path", nil)
			req.Method, req.Body = method, http.NoBody
			req.Header[header.HeaderOderKey] = order
			req.Header["User-Agent"] = []string{"only", "ignored"}
			req.Header["Cookie"] = []string{"a=b; c=d", "e=f"}
			req.Header["X-Test"] = []string{"one", "two"}
			cc := &ClientConn{peerMaxHeaderListSize: math.MaxUint64}
			cc.henc = hpack.NewEncoder(&cc.hbuf)
			raw, err := cc.encodeHeaders(req, true, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			fields, err := hpack.NewDecoder(4096, nil).DecodeFull(raw)
			if err != nil {
				t.Fatal(err)
			}
			h := make(map[string][]string)
			var size uint64
			for _, f := range fields {
				h[f.Name] = append(h[f.Name], f.Value)
				size += uint64(f.Size())
			}
			if (len(h[":path"]) > 0) != (method != "CONNECT") || h[":method"][0] == "" ||
				strings.Join(h["cookie"], "|") != "a=b|c=d|e=f" ||
				strings.Join(h["user-agent"], "|") != "only" || strings.Join(h["x-test"], "|") != "one|two" ||
				(len(h["content-length"]) > 0) != (method == "POST") {
				t.Errorf("method=%q fields=%v", method, h)
			}
			for _, limit := range []uint64{size - 1, size, size + 1} {
				cc.peerMaxHeaderListSize = limit
				if _, err := cc.encodeHeaders(req, true, "", nil); (err == nil) != (limit >= size) {
					t.Errorf("size=%d limit=%d err=%v", size, limit, err)
				}
			}
			for _, k := range []string{"X-One", "X-Two"} {
				req.Header.Set(k, "example\nvalue")
				if _, err := cc.encodeHeaders(req, true, "", nil); err == nil || !strings.Contains(err.Error(), k) || strings.Contains(err.Error(), "example") {
					t.Errorf("invalid field %q: %v", k, err)
				}
				delete(req.Header, k)
			}
		}
	}
}
