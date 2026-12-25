//go:build reqinvariants

package http3

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http"
	"reflect"
	"testing"

	"github.com/jwwsjlm/req/v3/internal/transport"
	"github.com/quic-go/qpack"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
)

type invariantH3Input struct {
	datagramStream
	data *bytes.Reader
}

func (s invariantH3Input) Read(p []byte) (int, error) { return s.data.Read(p) }

func TestProtocolInvariant(t *testing.T) {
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
				r := &countingByteReader{Reader: bytes.NewReader(payload)}
				_, err := parseSettingsFrame(r, uint64(len(payload)), 0, &rec)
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
	// X cases record counterexamples, not required future behavior.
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
		if err != context.Canceled || cl == nil || cl.useCount.Load() != 1 {
			t.Fatalf("expected a retained reference after cancellation, err %v", err)
		}
	})
	t.Run("X11-autoDecompression", func(t *testing.T) {
		// HEADERS with QPACK :status 200 followed by DATA "x".
		wire := bytes.NewReader([]byte{1, 3, 0, 0, 0xd9, 0, 1, 'x'})
		str := &Stream{datagramStream: invariantH3Input{data: wire}, frameParser: &frameParser{r: wire}}
		s := newRequestStream(t.Context(), &transport.Options{AutoDecompression: true}, str,
			nil, nil, qpack.NewDecoder(), false, 1024, &http.Response{})
		s.sentRequest = true
		res, err := s.ReadResponse()
		if err != nil || res.StatusCode != 200 || res.Body != nil || wire.Len() != 3 {
			t.Fatalf("resp %+v, err %v, remaining %d", res, err, wire.Len())
		}
	})
}
