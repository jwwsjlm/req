package main

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

func upload(c *gin.Context) {
	if _, err := io.Copy(io.Discard, c.Request.Body); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	c.String(http.StatusOK, "ok")
}

func main() {
	router := gin.Default()
	router.POST("/upload", upload)
	router.Run(":8888")
}
