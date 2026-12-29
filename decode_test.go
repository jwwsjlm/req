package req

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func BenchmarkAutoDecodeUTF16(b *testing.B) {
	raw := "\xff\xfe" + strings.Repeat("\x2d\x4e\x87\x65", 16<<10)
	want := "\ufeff" + strings.Repeat("中文", 16<<10)
	for _, size := range []int{1, 2, 8, 128, 4096, 65536} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			tr := T()
			buf := make([]byte, len(want))
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			for b.Loop() {
				r := newAutoDecodeReadCloser(io.NopCloser(strings.NewReader(raw)), tr)
				// Switch from a large initial read to the consumer's normal buffer size.
				for i, step := 0, len(raw); i < len(buf); step = size {
					n, err := io.ReadFull(r, buf[i:min(len(buf), i+step)])
					if err != nil {
						b.Fatal(err)
					}
					i += n
				}
				if n, err := r.Read(buf[:1]); n != 0 || err != io.EOF || string(buf) != want {
					b.Fatal("incorrect decoded body", n, err)
				}
				r.Close()
			}
		})
	}
}

func TestHistoricalDecodeReadSizes(t *testing.T) {
	const meta = "<meta charset=gbk>"
	for _, tc := range []struct{ prefix, data, want string }{
		{meta, "\xd6\xd0\xce\xc4", meta + "中文"},
		{"\xff\xfe", "A\x00\x2d\x4e", "\ufeffA中"},
		{"\xfe\xff", "\x00A\x4e\x2d", "\ufeffA中"},
		{"", "plain", "plain"},
	} {
		raw := tc.prefix + tc.data
		for size := 1; size <= len(raw)+32; size++ {
			src := iotest.DataErrReader(strings.NewReader(raw))
			r := newAutoDecodeReadCloser(io.NopCloser(src), T())
			buf := []byte(strings.Repeat("<meta charset=gbk>", size))[:size]
			n, err := r.Read(buf)
			got := string(buf[:n])
			for err == nil {
				n, err = r.Read(buf[:1])
				got += string(buf[:n])
			}
			r.Close()
			if err != io.EOF || got != tc.want {
				t.Fatalf("raw=%x size=%d got=%q want=%q err=%v", raw, size, got, tc.want, err)
			}
		}
	}
}

func TestHistoricalCharsetFragments(t *testing.T) {
	for _, tc := range []struct{ wire, want string }{
		{"\xff\xfe\x2d\x4e", "\ufeff中"},
		{"\xfe\xff\x4e\x2d", "\ufeff中"},
		{"<meta charset=gbk>\xd6\xd0", "<meta charset=gbk>中"},
		{"<MeTa charset='gbk'>\xd6\xd0", "<MeTa charset='gbk'>中"},
		{" \r\n<html><head><meta charset=gbk>\xd6\xd0", " \r\n<html><head><meta charset=gbk>中"},
		{"<html><!-- <meta charset=gbk> -->中", "<html><!-- <meta charset=gbk> -->中"},
		{"<meta title='>' charset=gbk>\xd6\xd0", "<meta title='>' charset=gbk>中"},
		{"\xffx", "\xffx"},
		{"\xfe", "\xfe"},
		{"<meter>", "<meter>"},
		{"<metadata>", "<metadata>"},
		{"<meta ", "<meta "},
	} {
		for i := 1; i <= len(tc.wire); i++ {
			src := io.MultiReader(strings.NewReader(tc.wire[:i]), strings.NewReader(tc.wire[i:]))
			if i == 1 {
				src = iotest.OneByteReader(src)
			}
			r := newAutoDecodeReadCloser(io.NopCloser(src), T())
			var got strings.Builder
			_, err := io.CopyBuffer(struct{ io.Writer }{&got}, r, make([]byte, i))
			r.Close()
			if err != nil || got.String() != tc.want {
				t.Errorf("cut=%d wire=%x got=%q err=%v", i, tc.wire, got.String(), err)
				break
			}
		}
	}
}

func TestHistoricalCharset(t *testing.T) {
	const marker = "<meta charset=gbk>"
	const raw = marker + "\xd6\xd0"
	for _, content := range []string{"text/html", "application/xhtml+xml", "text/html; charset=GbK", "text/html; charset=", "text/html; charset=utf-8", "application/octet-stream"} {
		for _, header := range []string{"", "Content-Encoding", "Accept-Encoding"} {
			for _, disabled := range []bool{false, true} {
				tr := T()
				if disabled {
					tr.DisableAutoDecode()
				} else {
					tr.DisableAutoDecode().EnableAutoDecode()
				}
				resp := &http.Response{Header: http.Header{"Content-Type": {content}}, Body: io.NopCloser(strings.NewReader(raw))}
				if header != "" {
					resp.Header.Set(header, "unknown")
				}
				tr.autoDecodeResponseBody(resp)
				got, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				want := raw
				if !disabled && header == "" && content != "application/octet-stream" && content != "text/html; charset=utf-8" {
					want = marker + "中"
				}
				if string(got) != want || err != nil {
					t.Errorf("type=%q header=%q disabled=%v got=%q err=%v", content, header, disabled, got, err)
				}
			}
		}
	}
}

func TestDecodeShortReadError(t *testing.T) {
	for tail, want := range map[string]string{"x": "\xffx", "\xfeA\x00": "\ufeffA"} {
		src := io.MultiReader(strings.NewReader("\xff"), iotest.DataErrReader(io.MultiReader(strings.NewReader(tail), iotest.ErrReader(io.ErrUnexpectedEOF))))
		r := newAutoDecodeReadCloser(io.NopCloser(src), T())
		var buf [8]byte
		n, firstErr := r.Read(buf[:2])
		if firstErr == nil && buf != [8]byte{buf[0], buf[1]} {
			t.Error("Read wrote past len(p)", buf)
		}
		got := string(buf[:n])
		err := firstErr
		if err == nil {
			var rest []byte
			rest, err = io.ReadAll(r)
			got += string(rest)
		}
		r.Close()
		if err != io.ErrUnexpectedEOF || got != want {
			t.Errorf("tail=%x got=%x err=%v", tail, got, err)
		}
	}
	for _, n := range []int{1, 16, 511, 512, 1024} {
		raw := strings.Repeat("x", n)
		r := newAutoDecodeReadCloser(io.NopCloser(iotest.DataErrReader(io.MultiReader(strings.NewReader(raw), iotest.ErrReader(io.ErrUnexpectedEOF)))), T())
		var buf [1]byte
		if n, err := r.Read(buf[:0]); n != 0 || err != nil {
			t.Fatal(n, err)
		}
		var got strings.Builder
		for {
			count, err := r.Read(buf[:])
			got.Write(buf[:count])
			if err != nil {
				if err != io.ErrUnexpectedEOF || got.String() != raw {
					t.Fatalf("size=%d got=%d err=%v", n, got.Len(), err)
				}
				break
			}
		}
		r.Close()
	}
}
