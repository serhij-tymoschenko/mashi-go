package server

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"mashi-go/data/network/dto"
)

func (h *handlers) notifyRoutes(r gin.IRouter) {
	r.POST("/api/mashi/release_notify", h.notify(true))
	r.POST("/api/mashi/approval_notify", h.notify(false))
	r.OPTIONS("/api/mashi/approval_notify", h.notify(false))
}

// notify posts the announcement to Discord in the background and answers 200 at once.
func (h *handlers) notify(isRelease bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var data dto.NotifyDto
		if err := c.ShouldBindJSON(&data); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}

		out, _ := json.MarshalIndent(data, "", "  ")
		log.Printf("NotifyDto: %s", out)

		h.Bot.Notify(data, isRelease)
		c.Status(http.StatusOK)
	}
}
