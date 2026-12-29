package http2

import (
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/jwwsjlm/req/v3/internal/transport"
)

func TestPoolInvariant(t *testing.T) {
	t.Run("M2-pool", func(t *testing.T) {
		keys := []string{"a", "b"}
		conns := []*ClientConn{{}, {}}
		for word := range 6 * 6 * 6 * 6 * 6 {
			p := new(clientConnPool)
			var edges [2][2]bool
			n := word
			for step := range 5 {
				op := n % 6
				n /= 6
				c := op % 2
				if op < 4 {
					p.mu.Lock()
					p.addConnLocked(keys[op/2], conns[c])
					p.mu.Unlock()
					edges[op/2][c] = true
				} else {
					p.MarkDead(conns[c])
					edges[0][c], edges[1][c] = false, false
				}
				for i, k := range keys {
					row, col := 0, 0
					for j, cc := range conns {
						if edges[i][j] {
							row++
						}
						if edges[j][i] {
							col++
						}
						if slices.Contains(p.conns[k], cc) != edges[i][j] || slices.Contains(p.keys[cc], k) != edges[i][j] {
							t.Fatalf("word %d step %d inconsistent edge %d,%d", word, step, i, j)
						}
					}
					if len(p.conns[k]) != row || len(p.keys[conns[i]]) != col {
						t.Fatalf("word %d step %d wrong degree at %d", word, step, i)
					}
				}
			}
		}
	})
	t.Run("X8-reservation", func(t *testing.T) {
		for count := 1; count <= 8; count++ {
			cc := &ClientConn{
				t:                    &Transport{Options: &transport.Options{}},
				nextStreamID:         1,
				reqHeaderMu:          make(chan struct{}, 1),
				maxConcurrentStreams: uint32(count),
			}
			for range count {
				if !cc.ReserveNewRequest() {
					t.Fatal("missing reservation")
				}
			}
			cc.closed = true
			for i := range count {
				req, err := http.NewRequest("GET", "https://example.test/", nil)
				if err != nil {
					t.Fatal(err)
				}
				if i%2 == 1 {
					req.Header.Set("Connection", "invalid")
				}
				_, err = cc.RoundTrip(req)
				if err == nil || i%2 == 0 && err != errClientConnUnusable || cc.streamsReserved != count-i-1 {
					t.Fatalf("count=%d request=%d err=%v reserved=%d", count, i, err, cc.streamsReserved)
				}
			}
		}
	})
	t.Run("X9-pipe", func(t *testing.T) {
		var p pipe
		p.CloseWithError(io.EOF)
		p.BreakWithError(io.ErrClosedPipe)
		if p.Err() != io.ErrClosedPipe {
			t.Fatalf("err %v", p.Err())
		}
	})
}
