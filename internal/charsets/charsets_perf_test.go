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
	} {
		enc, name := FindEncoding([]byte(tc.content))
		if name != tc.name || (enc != nil) != tc.decode {
			t.Errorf("FindEncoding(%q) = (%v, %q), want decode=%v, name=%q", tc.content, enc, name, tc.decode, tc.name)
		}
	}
}

func BenchmarkFindEncoding(b *testing.B) {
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
