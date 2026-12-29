package http3

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jwwsjlm/req/v3/internal/transport"
	"github.com/quic-go/qpack"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/quicvarint"
)

type invariantH3Input struct {
	datagramStream
	data *bytes.Reader
}

func (s invariantH3Input) Read(p []byte) (int, error) { return s.data.Read(p) }

func (s invariantH3Input) CancelRead(quic.StreamErrorCode)  {}
func (s invariantH3Input) CancelWrite(quic.StreamErrorCode) {}
func (s invariantH3Input) Write(p []byte) (int, error)      { return len(p), nil }

func TestH3ErrorMapping(t *testing.T) {
	for _, code := range []uint64{0, 0x10b, 1<<62 - 1} {
		for _, remote := range []bool{true, false} {
			app := &quic.ApplicationError{Remote: remote, ErrorCode: quic.ApplicationErrorCode(code), ErrorMessage: "msg"}
			stream := &quic.StreamError{Remote: !remote, ErrorCode: quic.StreamErrorCode(code + 1)}
			for _, err := range []error{nil, io.EOF, app, stream, errors.Join(app, stream)} {
				got := maybeReplaceError(err)
				if err == nil || err == io.EOF {
					if got != err {
						t.Fatalf("changed %v to %v", err, got)
					}
					continue
				}
				want := &Error{Remote: remote, ErrorCode: ErrCode(code), ErrorMessage: "msg"}
				if err != app {
					want = &Error{Remote: !remote, ErrorCode: ErrCode(code + 1)}
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("got %#v want %#v", got, want)
				}
			}
		}
	}
}

func TestH3UploadLength(t *testing.T) {
	cc := new(ClientConn)
	for _, size := range []int{1, 2, 8192} {
		for _, extra := range []int{-1, 0, 1, 8193} {
			body := bytes.NewReader(make([]byte, size+extra))
			str := &RequestStream{sentRequest: true, str: &Stream{datagramStream: invariantH3Input{}}}
			err := cc.sendRequestBody(str, body, int64(size), nil)
			if (extra == 0) != (err == nil) || body.Len() != max(extra-1, 0) {
				t.Errorf("declared=%d extra=%d left=%d err=%v", size, extra, body.Len(), err)
			}
		}
	}
}

type shortHeaderWriter struct{}

func (shortHeaderWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestHistoricalH3RequestFields(t *testing.T) {
	t.Run("wire", func(t *testing.T) {
		req, _ := http.NewRequest("GET", "https://example.test/", nil)
		sent := 0
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{WroteHeaders: func() { sent++ }}))
		w := newRequestWriter()
		if err := w.WriteRequestHeader(shortHeaderWriter{}, req, false, 0, nil, nil); err != io.ErrShortWrite || sent != 0 {
			t.Errorf("short write err=%v sent=%d", err, sent)
		}
		var rec parsedFrames
		for i, n := range []int{0, 80, 32000} {
			var wire bytes.Buffer
			req.Header.Set("X-Field", strings.Repeat("z", n))
			if err := w.WriteRequestHeader(&wire, req, false, 0, &rec, nil); err != nil || sent != i+1 || len(rec.created) != i+1 {
				t.Fatalf("n=%d sent=%d events=%d err=%v", n, sent, len(rec.created), err)
			}
			raw := rec.created[i].Raw
			p := frameParser{r: &wire}
			frame, err := p.ParseNext(nil)
			if err != nil || frame.(*headersFrame).Length != uint64(wire.Len()) || raw.PayloadLength != wire.Len() || raw.Length != wire.Len()+p.numRead {
				t.Fatalf("n=%d frame=%v raw=%+v payload=%d err=%v", n, frame, raw, wire.Len(), err)
			}
			var fields []qlog.HeaderField
			decode := qpack.NewDecoder().Decode(wire.Bytes())
			for {
				h, err := decode()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				fields = append(fields, qlog.HeaderField{Name: h.Name, Value: h.Value})
			}
			if !reflect.DeepEqual(fields, rec.created[i].Frame.Frame.(qlog.HeadersFrame).HeaderFields) {
				t.Fatalf("wire and qlog disagree at n=%d", n)
			}
		}
	})
	for _, host := range []string{"bad host", "host\n", "a/b"} {
		req, _ := http.NewRequest("GET", "https://example.test/", nil)
		req.Host = host
		var b bytes.Buffer
		if err := newRequestWriter().WriteRequestHeader(&b, req, false, 0, nil, nil); err == nil || b.Len() != 0 {
			t.Errorf("encoded invalid host %q", host)
		}
	}
	for _, method := range []string{"", "GET", "POST", "CONNECT"} {
		for _, size := range []int{-1, 0, 3} {
			req, _ := http.NewRequest("GET", "https://example.test/a?k=b", nil)
			req.Method = method
			req.Body = http.NoBody
			if size != 0 {
				req.Body = io.NopCloser(strings.NewReader("abc"))
				req.ContentLength = int64(size)
			}
			req.Header.Set("Cookie", "k=v; a=b")
			req.Header["User-Agent"] = []string{"only", "ignored"}
			w := newRequestWriter()
			fields := make(map[string][]string)
			trace := &httptrace.ClientTrace{WroteHeaderField: func(k string, vs []string) { fields[k] = append(fields[k], vs...) }}
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
			if err := w.WriteRequestHeader(io.Discard, req, true, 0, nil, nil); err != nil {
				t.Fatal(err)
			}
			wantLength := ""
			if size > 0 || size == 0 && method == "POST" {
				wantLength = strconv.Itoa(size)
			}
			if (len(fields[":path"]) > 0) != (method != "CONNECT") ||
				strings.Join(fields[":method"], "") != cmp.Or(method, "GET") ||
				strings.Join(fields["cookie"], "|") != "k=v; a=b" ||
				strings.Join(fields["user-agent"], "|") != "only" ||
				strings.Join(fields["content-length"], "|") != wantLength {
				t.Errorf("method=%q size=%d fields=%v", method, size, fields)
			}
		}
	}
	for _, k := range []string{"X-Field", "X-Other"} {
		req, _ := http.NewRequest("GET", "https://example.test/", nil)
		req.Header.Set(k, "example\nvalue")
		tr := new(Transport)
		for _, err := range []error{tr.validateRequest(req), newRequestWriter().WriteRequestHeader(io.Discard, req, false, 0, nil, nil)} {
			if err == nil || !strings.Contains(err.Error(), k) || strings.Contains(err.Error(), "example") {
				t.Errorf("invalid field %q reported as %v", k, err)
			}
		}
	}
}

func BenchmarkH3DataFrames(b *testing.B) {
	for _, size := range []int{16, 1024, 16384} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			const count = 256
			header := quicvarint.Append([]byte{0}, uint64(size))
			wire := bytes.Repeat(append(header, bytes.Repeat([]byte{'x'}, size)...), count)
			buf := make([]byte, size)
			b.SetBytes(count * int64(size))
			b.ReportAllocs()
			for b.Loop() {
				input := invariantH3Input{data: bytes.NewReader(wire)}
				str := &Stream{datagramStream: input, frameParser: &frameParser{r: input}}
				for range count {
					if n, err := str.Read(buf); err != nil || n != size || buf[n-1] != 'x' {
						b.Fatal(n, err)
					}
				}
				if _, err := str.Read(buf); err != io.EOF {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestH3ResponseLengths(t *testing.T) {
	var wireBytes, want []byte
	for i, size := range []int{1, 63, 64, 16383, 16384, 0, 7} {
		data := bytes.Repeat([]byte{byte(i)}, size)
		wireBytes = quicvarint.Append(append(wireBytes, 0), uint64(size))
		wireBytes = append(wireBytes, data...)
		want = append(want, data...)
	}
	for _, size := range []int{1, 64, 1024, 32768} {
		input := invariantH3Input{data: bytes.NewReader(wireBytes)}
		str := &Stream{datagramStream: input, frameParser: &frameParser{r: input}}
		var got bytes.Buffer
		_, err := io.CopyBuffer(struct{ io.Writer }{&got}, str, make([]byte, size))
		if err != nil || !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("read size %d got %d bytes err=%v", size, got.Len(), err)
		}
	}
	for _, frame := range [][]byte{{0, 3, 'x', 'y', 'z'}, {1, 2, 0, 0}, {0x40, 0x21, 0x40, 2, 1, 2}} {
		for end := 1; end < len(frame); end++ {
			wire := bytes.NewReader(frame[:end])
			str := &Stream{datagramStream: invariantH3Input{data: wire}, frameParser: &frameParser{r: wire}}
			str.parseTrailer = func(r io.Reader, hf *headersFrame) error {
				_, err := new(Conn).decodeTrailers(r, 0, hf, 1024)
				return err
			}
			if _, err := io.ReadAll(newResponseBody(str, -1, nil)); err != io.ErrUnexpectedEOF {
				t.Errorf("truncated frame %x err=%v", frame[:end], err)
			}
		}
	}
	for _, count := range []int{0, 1, 128} {
		wire := bytes.NewReader(append(bytes.Repeat([]byte{0, 0, 33, 1, 'y'}, count), 0, 1, 'x'))
		str := &Stream{datagramStream: invariantH3Input{data: wire}, frameParser: &frameParser{r: wire}}
		var b [1]byte
		if n, err := str.Read(b[:]); n != 1 || b[0] != 'x' || err != nil {
			t.Errorf("after %d empty frames got %q err=%v", count, b[:n], err)
		}
	}
	for _, declared := range []int{-1, 0, 1, 3, 4} {
		for actual := range 6 {
			data := append([]byte{0, byte(actual)}, bytes.Repeat([]byte("x"), actual)...)
			wire := bytes.NewReader(data)
			str := &Stream{datagramStream: invariantH3Input{data: wire}, frameParser: &frameParser{r: wire}}
			done := make(chan struct{})
			body := newResponseBody(str, int64(declared), done)
			b, err := io.ReadAll(body)
			want := actual
			var wantErr error
			if declared >= 0 && actual > declared {
				want, wantErr = declared, errTooMuchData
			} else if actual < declared {
				wantErr = io.ErrUnexpectedEOF
			}
			if err != wantErr || len(b) != want {
				t.Errorf("declared=%d actual=%d delivered=%d err=%v", declared, actual, len(b), err)
			}
			select {
			case <-done:
			default:
				t.Error("reader did not signal completion")
			}
			body.Close()
		}
	}
}

func TestH3ResponseFields(t *testing.T) {
	for _, status := range []string{"", "99", "100", "200", "404", "599", "699", "1000", "+20", "xyz"} {
		for _, field := range []string{"content-length", ":status", ":path", "connection", "x-ok"} {
			for _, value := range []string{"", "0", "1"} {
				fields := []qpack.HeaderField{{Name: ":status", Value: status}, {Name: field, Value: value}}
				decode := func() (qpack.HeaderField, error) {
					if len(fields) == 0 {
						return qpack.HeaderField{}, io.EOF
					}
					h := fields[0]
					fields = fields[1:]
					return h, nil
				}
				var resp http.Response
				err := updateResponseFromHeaders(&resp, decode, 1024, nil, nil)
				code, _ := strconv.Atoi(status)
				ok := code >= 100 && code <= 999 && (field == "content-length" && value != "" || field == "x-ok")
				if (err == nil) != ok || ok && resp.StatusCode != code {
					t.Errorf("status=%q %s=%q code=%d err=%v", status, field, value, resp.StatusCode, err)
				}
			}
		}
	}
}

func TestH3Trailers(t *testing.T) {
	var c Conn
	c.decoder = qpack.NewDecoder()
	encode := func(fields ...qpack.HeaderField) []byte {
		var b bytes.Buffer
		e := qpack.NewEncoder(&b)
		for _, field := range fields {
			if err := e.WriteField(field); err != nil {
				t.Fatal(err)
			}
		}
		e.Close()
		return b.Bytes()
	}
	for _, name := range []string{"x-check", "x-a"} {
		var res http.Response
		block := encode(qpack.HeaderField{Name: ":status", Value: "103"}, qpack.HeaderField{Name: "trailer", Value: name})
		if err := updateResponseFromHeaders(&res, c.decoder.Decode(block), 1024, nil, nil); err != nil || len(res.Trailer) != 1 {
			t.Fatalf("announced %q: %v %v", name, res.Trailer, err)
		}
		block = encode(qpack.HeaderField{Name: ":status", Value: "200"})
		if err := updateResponseFromHeaders(&res, c.decoder.Decode(block), 1024, nil, nil); err != nil || res.Trailer != nil {
			t.Errorf("stale trailer %q: %v %v", name, res.Trailer, err)
		}
		for _, count := range []int{1, 2, 7} {
			fields := make([]qpack.HeaderField, count)
			for i := range fields {
				fields[i] = qpack.HeaderField{Name: name, Value: "ok"}
			}
			block = encode(fields...)
			size := count * (len(name) + 2 + 32)
			for _, limit := range []int{size - 1, size, size + 1} {
				var rec parsedFrames
				c.qlogger = &rec
				got, err := c.decodeTrailers(bytes.NewReader(block), 0, &headersFrame{Length: uint64(len(block)), headerLen: 2}, limit)
				if len(rec.events) != 1 || rec.events[0].Raw.Length != len(block)+2 {
					t.Errorf("trailer frame length count=%d limit=%d events=%v", count, limit, rec.events)
				}
				if limit < size && !errors.Is(err, errHeaderTooLarge) || limit >= size && (err != nil || len(got.Values(name)) != count) {
					t.Errorf("count=%d size=%d limit=%d trailer=%v err=%v", count, size, limit, got, err)
				}
			}
		}
	}
	for _, name := range []string{":status", "X-Upper", "contains space", "connection"} {
		block := encode(qpack.HeaderField{Name: name, Value: "200"})
		if _, err := c.decodeTrailers(bytes.NewReader(block), 0, &headersFrame{Length: uint64(len(block))}, 1024); err == nil {
			t.Errorf("accepted trailer %q", name)
		}
	}
}

func TestProtocolInvariant(t *testing.T) {
	t.Run("M4-control", func(t *testing.T) {
		check := func(wire []byte, busy, settings bool, limit quic.StreamID, code ErrCode) {
			t.Helper()
			c := &Conn{receivedSettings: make(chan struct{}), maxStreamID: invalidStreamID}
			if busy {
				c.streams = map[quic.StreamID]*stateTrackingStream{0: {}}
			}
			var closed []ErrCode
			c.handleControlStream(frameParser{r: bytes.NewReader(wire), closeConn: func(e quic.ApplicationErrorCode, _ string) error {
				closed = append(closed, ErrCode(e))
				return nil
			}})
			select {
			case <-c.ReceivedSettings():
				if !settings || !c.Settings().EnableExtendedConnect {
					t.Fatalf("wire %x settings=%v", wire, c.Settings())
				}
			default:
				if settings || c.Settings() != nil {
					t.Fatalf("wire %x missing notification", wire)
				}
			}
			if len(closed) != 1 || closed[0] != code || c.maxStreamID != limit {
				t.Fatalf("wire %x busy=%t got (%v,%v) want (%v,%v)", wire, busy, closed, c.maxStreamID, code, limit)
			}
		}
		check(nil, false, false, -1, ErrCodeClosedCriticalStream)
		check([]byte{7, 1, 0}, false, false, -1, ErrCodeMissingSettings)
		check([]byte{4, 2, 8}, false, false, -1, ErrCodeFrameError)
		for _, reserved := range []byte{2, 6, 8, 9} {
			check([]byte{reserved, 0}, false, false, -1, ErrCodeFrameUnexpected)
		}
		prefix := []byte{4, 2, 8, 1, 33, 1, 'x'}
		check(append(prefix, 4, 0), false, true, -1, ErrCodeFrameUnexpected)
		check(append(prefix, 7, 2, 0, 0), true, true, -1, ErrCodeFrameError)
		check(append(quicvarint.Append(append(prefix, 7), 1<<32+1), 0), true, true, -1, ErrCodeFrameError)
		for a := range byte(16) {
			for b := range byte(16) {
				wire := append(prefix, 7, 1, a, 7, 1, b)
				if a%4 != 0 {
					check(wire, false, true, -1, ErrCodeIDError)
					check(wire, true, true, -1, ErrCodeIDError)
					continue
				}
				check(wire, false, true, quic.StreamID(a), ErrCodeNoError)
				if b%4 == 0 && b <= a {
					check(wire, true, true, quic.StreamID(b), ErrCodeClosedCriticalStream)
				} else {
					check(wire, true, true, quic.StreamID(a), ErrCodeIDError)
				}
			}
		}
	})
	t.Run("requestOwnership", func(t *testing.T) {
		for n := range 4 {
			a, b := new(uploadBody), new(uploadBody)
			req := &http.Request{Body: a}
			closeBody := requestCloser(req)
			req.Body = b
			for range n + 1 {
				closeBody()
			}
			if a.closed.Load() != 1 || b.closed.Load() != 0 {
				t.Errorf("%d calls closed original=%d replacement=%d", n+1, a.closed.Load(), b.closed.Load())
			}
		}
	})
	t.Run("closeDuringDial", func(t *testing.T) {
		started := make(chan struct{})
		tr := new(Transport)
		tr.Dial = func(ctx context.Context, _ string, _ *tls.Config, _ *quic.Config) (*quic.Conn, error) {
			close(started)
			<-ctx.Done()
			if err := tr.AddConn(ctx, "example.test"); err != ErrTransportClosed {
				t.Errorf("closed transport admitted a new dial: %v", err)
			}
			return nil, ctx.Err()
		}
		done := make(chan error, 2)
		go func() { done <- tr.AddConn(t.Context(), "example.test") }()
		<-started
		go func() { done <- tr.Close() }()
		for range 2 {
			select {
			case err := <-done:
				if err != nil && err != context.Canceled {
					t.Error(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("close blocked a dial callback")
			}
		}
	})
	t.Run("M3-settings", func(t *testing.T) {
		var absent, off, on any = int64(-1), int64(0), int64(1)
		if _, legacy := any(qlog.SettingsFrame{}.Datagram).(*bool); legacy {
			absent, off, on = (*bool)(nil), new(false), new(true)
		}
		values := [2]any{off, on}
		alphabet := [][2]byte{{8, 0}, {8, 1}, {8, 2}, {51, 0}, {51, 1}, {51, 2}, {6, 0}, {33, 0}}
		accepted := 0
		for length, count := 0, 1; length <= 3; length, count = length+1, count*len(alphabet) {
			for word := range count {
				var payload []byte
				flags := map[byte]any{8: absent, 51: absent}
				ok := true
				n := word
				for range length {
					pair := alphabet[n%len(alphabet)]
					n /= len(alphabet)
					id, val := pair[0], pair[1]
					for i := 0; i < len(payload); i += 2 {
						ok = ok && payload[i] != id
					}
					if _, flag := flags[id]; flag {
						if val > 1 {
							ok = false
						} else {
							flags[id] = values[val]
						}
					}
					payload = append(payload, id, val)
				}
				var rec settingsRecorder
				p := frameParser{r: bytes.NewReader(payload)}
				_, err := p.parseSettingsFrame(uint64(len(payload)), &rec)
				if (err == nil) != ok {
					t.Fatalf("payload %x, err %v", payload, err)
				}
				if ok {
					accepted++
					if !reflect.DeepEqual(rec.frame.Datagram, flags[51]) || !reflect.DeepEqual(rec.frame.ExtendedConnect, flags[8]) {
						t.Fatalf("payload %x, frame %+v", payload, rec.frame)
					}
				}
			}
		}
		if accepted != 105 {
			t.Fatalf("accepted %d", accepted)
		}
	})
	t.Run("X10-canceledDial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		tr := &Transport{Options: &transport.Options{}, Dial: func(context.Context, string, *tls.Config, *quic.Config) (*quic.Conn, error) {
			cancel()
			<-release
			return nil, context.Canceled
		}}
		defer tr.Close()
		defer close(release)
		req, err := http.NewRequestWithContext(ctx, "GET", "https://example.test/", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tr.RoundTrip(req)
		cl := tr.clients["example.test:443"]
		if err != context.Canceled || cl == nil || cl.useCount.Load() != 0 {
			t.Fatalf("expected no retained reference after cancellation, err %v", err)
		}
	})
	t.Run("staleDial", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		fail := errors.New("old dial failed")
		tr := &Transport{Options: &transport.Options{}, Dial: func(context.Context, string, *tls.Config, *quic.Config) (*quic.Conn, error) {
			close(started)
			<-release
			return nil, fail
		}}
		req, err := http.NewRequest("GET", "https://example.test/", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := tr.RoundTrip(req); done <- err }()
		<-started
		const key = "example.test:443"
		next := new(roundTripperWithCount)
		tr.mutex.Lock()
		prev := tr.clients[key]
		tr.clients[key] = next
		tr.mutex.Unlock()
		close(release)
		if err := <-done; err != fail || tr.clients[key] != next || prev.useCount.Load() != 0 {
			t.Fatalf("err=%v replacement=%v old references=%d", err, tr.clients[key] == next, prev.useCount.Load())
		}
	})
	t.Run("X11-autoDecompression", func(t *testing.T) {
		// HEADERS with QPACK :status 200 followed by DATA "x".
		wire := bytes.NewReader([]byte{1, 3, 0, 0, 0xd9, 0, 1, 'x'})
		str := &Stream{datagramStream: invariantH3Input{data: wire}, frameParser: &frameParser{r: wire}}
		s := newRequestStream(t.Context(), &transport.Options{AutoDecompression: true}, str,
			nil, nil, qpack.NewDecoder(), 1024, &http.Response{})
		s.sentRequest = true
		res, err := s.ReadResponse()
		if err != nil || res.StatusCode != 200 || res.Body == nil || wire.Len() != 3 {
			t.Fatalf("resp %+v, err %v, remaining %d", res, err, wire.Len())
		}
		if b, err := io.ReadAll(res.Body); err != nil || string(b) != "x" {
			t.Fatalf("data %q, err %v", b, err)
		}
	})
}
