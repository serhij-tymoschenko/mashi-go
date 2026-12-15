package server

import (
	"errors"
	"net/http"
	"strconv"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	"mashi-go/data/db/daos"
	"mashi-go/data/models/img"
	"mashi-go/services/server/models"
	"mashi-go/utils/helpers"
)

const (
	historyImageBaseURL = "https://katzemon.com/api/mashi/app/history/image/"
	defaultHistoryLimit = 20
	maxHistoryLimit     = 100
)

func (h *handlers) historyRoutes(r gin.IRouter) {
	g := r.Group("/api/mashi/app/history")
	g.DELETE("/delete/:wallet", h.deleteHistoryByWallet)
	g.GET("/:wallet", h.getHistory)
	g.GET("/image/:id", h.getHistoryImage)
	g.DELETE("/image/delete/:id", h.deleteHistoryImage)
}

func (h *handlers) deleteHistoryByWallet(c *gin.Context) {
	if err := h.History.DeleteHistoryByWallet(c.Request.Context(), c.Param("wallet")); err != nil {
		internalError(c, err)
		return
	}
	c.Status(http.StatusOK)
}

// getHistory returns one page of the wallet's renders, newest first.
// Query: page (from 1, default 1), limit (1..100, default 20).
func (h *handlers) getHistory(c *gin.Context) {
	wallet := c.Param("wallet")
	page := max(queryInt(c, "page", 1), 1)
	limit := min(max(queryInt(c, "limit", defaultHistoryLimit), 1), maxHistoryLimit)
	offset := (page - 1) * limit

	// Fetch one extra row to learn whether another page exists.
	records, err := h.History.GetHistoryByWalletPaginated(c.Request.Context(), wallet, limit+1, offset)
	if err != nil {
		internalError(c, err)
		return
	}
	hasNextPage := len(records) > limit
	if hasNextPage {
		records = records[:limit]
	}

	items := make([]models.HistoryItemResponse, 0, len(records)) // [] rather than null when empty
	for _, rec := range records {
		t := img.Unknown
		if len(rec.Image) > 0 {
			t = helpers.GetImageType(rec.Image)
		}
		id := rec.Id.String()
		items = append(items, models.HistoryItemResponse{
			ID:        id,
			Wallet:    rec.Wallet,
			ImageURL:  historyImageBaseURL + id,
			Timestamp: rec.Timestamp.UTC().Format(time.RFC3339Nano),
			ImageType: string(t),
		})
	}

	c.JSON(http.StatusOK, models.HistoryPageResponse{Items: items, HasNextPage: hasNextPage})
}

// getHistoryImage serves the image of one history record with its real content type.
func (h *handlers) getHistoryImage(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid id")
		return
	}

	rec, err := h.History.GetHistoryByID(c.Request.Context(), id)
	if errors.Is(err, daos.ErrNotFound) || (err == nil && len(rec.Image) == 0) {
		c.String(http.StatusNotFound, "Image not found")
		return
	}
	if err != nil {
		internalError(c, err)
		return
	}

	contentType := http.DetectContentType(rec.Image) // PNG, GIF and WebP are recognised
	if t := helpers.GetImageType(rec.Image); t != img.Unknown {
		contentType = helpers.GetMime(t)
	}
	c.Data(http.StatusOK, contentType, rec.Image)
}

func (h *handlers) deleteHistoryImage(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid id")
		return
	}
	if err := h.History.DeleteHistory(c.Request.Context(), id); err != nil {
		internalError(c, err)
		return
	}
	c.Status(http.StatusOK)
}

// queryInt returns the query parameter as an int, or def if it is missing or not a number.
func queryInt(c *gin.Context, name string, def int) int {
	if v, err := strconv.Atoi(c.Query(name)); err == nil {
		return v
	}
	return def
}
