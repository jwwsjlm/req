package dump

import (
	"bytes"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type testDumpOptions struct {
	output io.Writer
	async  bool
}

func (o testDumpOptions) Output() io.Writer {
	return o.output
}

func (o testDumpOptions) RequestHeaderOutput() io.Writer {
	return o.output
}

func (o testDumpOptions) RequestBodyOutput() io.Writer {
	return o.output
}

func (o testDumpOptions) ResponseHeaderOutput() io.Writer {
	return o.output
}

func (o testDumpOptions) ResponseBodyOutput() io.Writer {
	return o.output
}

func (o testDumpOptions) RequestHeader() bool {
	return true
}

func (o testDumpOptions) RequestBody() bool {
	return true
}

func (o testDumpOptions) ResponseHeader() bool {
	return true
}

func (o testDumpOptions) ResponseBody() bool {
	return true
}

func (o testDumpOptions) Async() bool {
	return o.async
}

func (o testDumpOptions) Clone() Options {
	return o
}

func TestDumperStopUnblocksAsyncDump(t *testing.T) {
	var buf bytes.Buffer
	d := NewDumper(testDumpOptions{
		output: &buf,
		async:  true,
	})
	d.Stop()
	d.Stop()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 41 {
			d.DumpDefault([]byte("x"))
		}
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("async dump blocked after Stop")
	}
}

func TestHistoricalAsyncDump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, size := range []int{0, 1, 19, 20, 21, 257} {
			var got, want bytes.Buffer
			d := NewDumper(testDumpOptions{output: &got, async: true})
			done := make(chan struct{})
			go func() {
				defer close(done)
				for i := range size {
					b := []byte{byte(i)}
					d.DumpDefault(b)
					b[0]++
				}
			}()
			synctest.Wait()
			select {
			case <-done:
			default:
				t.Errorf("a request-level dump stalled at %d writes", size)
			}
			var stop sync.WaitGroup
			for range 4 {
				stop.Go(d.Stop)
			}
			stop.Wait()
			<-done
			d.DumpDefault([]byte("late"))
			for i := range size {
				want.WriteByte(byte(i))
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Errorf("async size=%d got=%d bytes", size, got.Len())
			}
		}
	})
}

func TestHistoricalDumpClones(t *testing.T) {
	for _, async := range []bool{false, true} {
		for _, writers := range []int{1, 2, 16} {
			var output bytes.Buffer
			d := NewDumper(testDumpOptions{output: &output, async: async})
			var all sync.WaitGroup
			for i := range writers {
				all.Go(func() {
					c := d.Clone()
					c.StartAsync()
					defer c.Stop()
					for range 127 {
						c.DumpDefault([]byte{byte(i)})
					}
				})
			}
			all.Wait()
			d.Stop()
			for i := range writers {
				if bytes.Count(output.Bytes(), []byte{byte(i)}) != 127 {
					t.Fatalf("async=%v writers=%d missing output for %d", async, writers, i)
				}
			}
		}
	}
}
