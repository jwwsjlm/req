package main

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUploadPrefix(t *testing.T) {
	router := gin.New()
	router.POST("/upload", upload)
	for failed := 0; failed <= 3; failed++ {
		t.Chdir(t.TempDir())
		if err := os.Mkdir(strconv.Itoa(failed), 0700); err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		for i := range 3 {
			part, err := w.CreateFormFile("files", strconv.Itoa(i))
			if err != nil {
				t.Fatal(err)
			}
			part.Write([]byte{byte(i)})
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/upload", &body)
		r.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, r)
		if failed < 3 && rec.Code != 400 || failed == 3 && rec.Code != 200 {
			t.Fatalf("failed=%d status=%d", failed, rec.Code)
		}
		for i := range 3 {
			got, err := os.ReadFile(strconv.Itoa(i))
			if i < failed && (err != nil || !bytes.Equal(got, []byte{byte(i)})) || i >= failed && err == nil {
				t.Errorf("failed=%d file=%d data=%x err=%v", failed, i, got, err)
			}
		}
	}
}
