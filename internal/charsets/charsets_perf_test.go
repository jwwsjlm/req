package charsets

import (
	"bytes"
	"strconv"
	"testing"
)

func TestFindEncodingTextAndMarkup(t *testing.T) {
	for _, tc := range []struct {
		content, name string
		decode        bool
	}{
		{"", "", false},
		{"中文 &lt;meta charset=gbk&gt;", "", false},
		{"\xef\xbb\xbfplain text", "utf-8", false},
		{"\xff\xfeA\x00", "utf-16le", true},
		{"1 < 2", "", false},
		{"text <MeTa ChArSeT='windows-1252'>", "windows-1252", true},
		{"<p>hello</p><META charset=gbk>", "gbk", true},
		{"<!-- <meta charset=gbk> -->", "", false},
		{"<script>var s = '<meta charset=gbk>'</script>", "", false},
		{"<metacharset=gbk>", "", false},
	} {
		enc, name := FindEncoding([]byte(tc.content))
		if name != tc.name || (enc != nil) != tc.decode {
			t.Errorf("FindEncoding(%q) = (%v, %q), want decode=%v, name=%q", tc.content, enc, name, tc.decode, tc.name)
		}
	}
}

func FuzzEncodingPrescan(f *testing.F) {
	for _, tag := range []string{"<META charset=g&#98;k>", "<meta http-equiv=content-type content='text/html;charset=big5'>", "<meta charset=utf-16>", "<math>", "a = b", "<!-- <meta charset=gbk> -->", "plain"} {
		f.Add([]byte(tag))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, bom := range boms {
			if bytes.HasPrefix(b, bom.bom) {
				return
			}
		}
		want, label := prescan(b)
		got, name := FindEncoding(b)
		if label != name || (got == nil) != (want == nil || label == "utf-8") {
			t.Fatalf("prescan=%q detected=%q input=%q", label, name, b)
		}
	})
}

func BenchmarkFindEncoding(b *testing.B) {
	for _, size := range []int{128, 1024, 8192, 65536} {
		b.Run("Markup"+strconv.Itoa(size), func(b *testing.B) {
			content := bytes.Repeat([]byte("<p>some text</p>"), size/16)
			b.SetBytes(int64(len(content)))
			b.ReportAllocs()
			for b.Loop() {
				if enc, name := FindEncoding(content); enc != nil || name != "" {
					b.Fatal(enc, name)
				}
			}
		})
	}
	for _, size := range []int{128, 1024, 8192} {
		b.Run("Text"+strconv.Itoa(size), func(b *testing.B) {
			content := bytes.Repeat([]byte("some plain text "), size/16)
			b.ReportAllocs()
			for b.Loop() {
				if enc, name := FindEncoding(content); enc != nil || name != "" {
					b.Fatal(enc, name)
				}
			}
		})
	}
	b.Run("HTML", func(b *testing.B) {
		content := []byte("<!doctype html><html><head><meta charset=utf-8></head></html>")
		b.ReportAllocs()
		for b.Loop() {
			if enc, name := FindEncoding(content); enc != nil || name != "utf-8" {
				b.Fatal(enc, name)
			}
		}
	})
}
