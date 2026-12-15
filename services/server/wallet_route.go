package server

import (
	_ "embed"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

// wallet-connect.html must sit next to this file; it is compiled into the binary.
//
//go:embed wallet-connect.html
var walletConnectHTML []byte

func (h *handlers) walletRoutes(r gin.IRouter) {
	r.GET("/wallet/connect/:discord_id", func(c *gin.Context) {
		if _, err := strconv.ParseInt(c.Param("discord_id"), 10, 64); err != nil {
			c.String(http.StatusBadRequest, "Invalid id")
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Data(http.StatusOK, "text/html; charset=utf-8", walletConnectHTML)
	})
}
