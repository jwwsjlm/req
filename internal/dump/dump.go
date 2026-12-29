package dump

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
)

// Options controls the dump behavior.
type Options interface {
	Output() io.Writer
	RequestHeaderOutput() io.Writer
	RequestBodyOutput() io.Writer
	ResponseHeaderOutput() io.Writer
	ResponseBodyOutput() io.Writer
	RequestHeader() bool
	RequestBody() bool
	ResponseHeader() bool
	ResponseBody() bool
	Async() bool
	Clone() Options
}

func (d *Dumper) WrapResponseBodyReadCloser(rc io.ReadCloser) io.ReadCloser {
	return &dumpResponseBodyReadCloser{rc, d}
}

type dumpResponseBodyReadCloser struct {
	io.ReadCloser
	dump *Dumper
}

func (r *dumpResponseBodyReadCloser) Read(p []byte) (n int, err error) {
	n, err = r.ReadCloser.Read(p)
	r.dump.DumpResponseBody(p[:n])
	if err == io.EOF {
		r.dump.DumpDefault([]byte("\r\n"))
	}
	return
}

func (d *Dumper) WrapRequestBodyWriteCloser(rc io.WriteCloser) io.WriteCloser {
	return &dumpRequestBodyWriteCloser{rc, d}
}

type dumpRequestBodyWriteCloser struct {
	io.WriteCloser
	dump *Dumper
}

func (w *dumpRequestBodyWriteCloser) Write(p []byte) (n int, err error) {
	n, err = w.WriteCloser.Write(p)
	w.dump.DumpRequestBody(p[:n])
	return
}

type dumpRequestHeaderWriter struct {
	w    io.Writer
	dump *Dumper
}

func (w *dumpRequestHeaderWriter) Write(p []byte) (n int, err error) {
	n, err = w.w.Write(p)
	w.dump.DumpRequestHeader(p[:n])
	return
}

func (d *Dumper) WrapRequestHeaderWriter(w io.Writer) io.Writer {
	return &dumpRequestHeaderWriter{
		w:    w,
		dump: d,
	}
}

type dumpRequestBodyWriter struct {
	w    io.Writer
	dump *Dumper
}

func (w *dumpRequestBodyWriter) Write(p []byte) (n int, err error) {
	n, err = w.w.Write(p)
	w.dump.DumpRequestBody(p[:n])
	return
}

func (d *Dumper) WrapRequestBodyWriter(w io.Writer) io.Writer {
	return &dumpRequestBodyWriter{
		w:    w,
		dump: d,
	}
}

// GetResponseHeaderDumpers return Dumpers which need dump response header.
func GetResponseHeaderDumpers(ctx context.Context, dump *Dumper) Dumpers {
	dumpers := GetDumpers(ctx, dump)
	var ds []*Dumper
	for _, d := range dumpers {
		if d.ResponseHeader() {
			ds = append(ds, d)
		}
	}
	return Dumpers(ds)
}

// Dumpers is an array of Dumpper
type Dumpers []*Dumper

// ShouldDump is true if Dumper is not empty.
func (ds Dumpers) ShouldDump() bool {
	return len(ds) > 0
}

func (ds Dumpers) DumpResponseHeader(p []byte) {
	for _, d := range ds {
		d.DumpResponseHeader(p)
	}
}

// Dumper is the dump tool.
type Dumper struct {
	Options
	writeMu          *sync.Mutex // clones can write to the same output
	mu               sync.Mutex
	changed          *sync.Cond
	ch               chan dumpTask
	running, stopped bool
}

type dumpTask struct {
	data   []byte
	output io.Writer
}

func NewDumper(opt Options) *Dumper {
	d := &Dumper{Options: opt, writeMu: new(sync.Mutex)}
	d.changed = sync.NewCond(&d.mu)
	return d
}

func (d *Dumper) SetOptions(opt Options) {
	d.Flush()
	d.Options = opt
}

func (d *Dumper) Clone() *Dumper {
	if d == nil {
		return nil
	}
	clone := NewDumper(d.Options.Clone())
	clone.writeMu = d.writeMu
	return clone
}

func (d *Dumper) DumpTo(p []byte, output io.Writer) {
	if len(p) == 0 || output == nil {
		return
	}
	if !d.Async() {
		d.write(p, output)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ch == nil {
		d.ch = make(chan dumpTask, 20)
	}
	for !d.stopped && len(d.ch) == cap(d.ch) {
		d.changed.Wait()
	}
	if d.stopped {
		return
	}
	d.ch <- dumpTask{bytes.Clone(p), output}
	if !d.running {
		d.running = true
		go d.run()
	}
}

func (d *Dumper) DumpDefault(p []byte) {
	d.DumpTo(p, d.Output())
}

func (d *Dumper) DumpRequestHeader(p []byte) {
	d.DumpTo(p, d.RequestHeaderOutput())
}

func (d *Dumper) DumpRequestBody(p []byte) {
	d.DumpTo(p, d.RequestBodyOutput())
}

func (d *Dumper) DumpResponseHeader(p []byte) {
	d.DumpTo(p, d.ResponseHeaderOutput())
}

func (d *Dumper) DumpResponseBody(p []byte) {
	d.DumpTo(p, d.ResponseBodyOutput())
}

func (d *Dumper) Stop() {
	d.mu.Lock()
	d.stopped = true
	d.changed.Broadcast()
	d.mu.Unlock()
	d.Flush()
}

func (d *Dumper) Flush() {
	d.mu.Lock()
	for d.running {
		d.changed.Wait()
	}
	d.mu.Unlock()
}

func (d *Dumper) Start() {
	d.mu.Lock()
	for !d.stopped || d.running {
		d.changed.Wait()
	}
	d.mu.Unlock()
}

// StartAsync prepares the queue. A worker exists only while writes are pending.
func (d *Dumper) StartAsync() {
	d.mu.Lock()
	if d.Async() && d.ch == nil {
		d.ch = make(chan dumpTask, 20)
	}
	d.mu.Unlock()
}

func (d *Dumper) run() {
	d.mu.Lock()
	for len(d.ch) > 0 {
		task := <-d.ch
		d.changed.Broadcast()
		d.mu.Unlock()
		d.write(task.data, task.output)
		d.mu.Lock()
	}
	d.running = false
	d.changed.Broadcast()
	d.mu.Unlock()
}

func (d *Dumper) write(p []byte, output io.Writer) {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, _ = output.Write(p)
}

type dumperKeyType int

const DumperKey dumperKeyType = iota

func GetDumpers(ctx context.Context, dump *Dumper) []*Dumper {
	dumps := []*Dumper{}
	if dump != nil {
		dumps = append(dumps, dump)
	}
	if ctx == nil {
		return dumps
	}
	if d, ok := ctx.Value(DumperKey).(*Dumper); ok {
		dumps = append(dumps, d)
	}
	return dumps
}

func WrapResponseBodyIfNeeded(res *http.Response, req *http.Request, dump *Dumper) {
	dumps := GetDumpers(req.Context(), dump)
	for _, d := range dumps {
		if d.ResponseBody() {
			res.Body = d.WrapResponseBodyReadCloser(res.Body)
		}
	}
}
