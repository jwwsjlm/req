package altsvc

import (
	"sync"
	"testing"
	"time"
)

func TestHistoricalAltSvcJar(t *testing.T) {
	j := NewAltSvcJar()
	const key = "https://example.test:443"
	active := &AltSvc{Protocol: "h3", Expire: time.Now().Add(time.Hour)}
	for _, n := range []int{1, 4, 16} {
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() { j.GetAltSvc(key) })
			wg.Go(func() { j.SetAltSvc(key, active) })
		}
		wg.Wait()
		if got := j.GetAltSvc(key); got != active {
			t.Fatalf("writers=%d entry=%v", n, got)
		}
		j.SetAltSvc(key, &AltSvc{Expire: time.Now().Add(-time.Hour)})
		if j.GetAltSvc(key) != nil || len(j.entries) != 0 {
			t.Fatal("expired entry still visible")
		}
	}
}
