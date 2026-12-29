package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/gin-gonic/gin"
)

func TestUploadCompletion(t *testing.T) {
	router := gin.New()
	router.POST("/upload", upload)
	for _, n := range []int{0, 1, 32769} {
		for _, fail := range []bool{false, true} {
			want := http.StatusOK
			var body io.Reader = strings.NewReader(strings.Repeat("h", n))
			if fail {
				want = http.StatusBadRequest
				body = io.MultiReader(body, iotest.ErrReader(io.ErrUnexpectedEOF))
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/upload", body))
			if rec.Code != want || (rec.Body.String() == "ok") == fail {
				t.Errorf("n=%d fail=%t code=%d body=%q", n, fail, rec.Code, rec.Body)
			}
		}
	}
}
