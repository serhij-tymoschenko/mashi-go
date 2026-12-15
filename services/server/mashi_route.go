package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"

	"mashi-go/data/db/daos"
	"mashi-go/data/models/download"
	"mashi-go/data/models/img"
	"mashi-go/data/repos"
	"mashi-go/services/server/models"
)

const (
	ipfsGateway     = "https://round-peach-hippopotamus.myfilebase.com/ipfs/"
	generateTimeout = 10 * time.Minute
	cacheTimeout    = 2 * time.Minute // fetch from IPFS + convert, independent of the client
)

// imageFetches makes concurrent requests for the same uncached image share one fetch.
var imageFetches singleflight.Group

var walletRegex = regexp.MustCompile(`^0x[a-fA-F0-9]{40}$`)

func (h *handlers) mashiRoutes(r gin.IRouter) {
	g := r.Group("/api/mashi/app")
	g.POST("/wallet/connect", h.connectWallet)
	g.GET("/wallet/:user_id", h.getWallet)
	g.GET("/image/type/:image_id", h.getImageType)
	g.GET("/image/:image_id", h.getImage)
	g.GET("/generate/:wallet_id", h.generate)
}

func (h *handlers) connectWallet(c *gin.Context) {
	var body models.WalletConnectRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.String(http.StatusBadRequest, "Invalid request body")
		return
	}

	wallet := strings.TrimSpace(body.Address)
	if !walletRegex.MatchString(wallet) {
		c.String(http.StatusBadRequest, "Invalid wallet")
		return
	}
	wallet = strings.ToLower(wallet)

	userID, err := strconv.ParseInt(body.Params["userId"], 10, 64)
	if err != nil {
		c.String(http.StatusBadRequest, "Missing or invalid userId")
		return
	}

	ctx := c.Request.Context()
	exists, err := h.Users.Exists(ctx, wallet)
	if err != nil {
		internalError(c, err)
		return
	}
	if exists {
		c.String(http.StatusConflict, "Wallet already taken")
		return
	}

	err = h.Users.ConnectWallet(ctx, userID, wallet)
	if errors.Is(err, daos.ErrWalletAlreadyRegistered) { // taken between the check and the insert
		c.String(http.StatusConflict, "Wallet already taken")
		return
	}
	if err != nil {
		internalError(c, err)
		return
	}
	c.String(http.StatusOK, "Wallet connected")
}

func (h *handlers) getWallet(c *gin.Context) {
	userID, err := strconv.ParseInt(c.Param("user_id"), 10, 64)
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid user id")
		return
	}

	wallet, err := h.Users.GetWallet(c.Request.Context(), userID)
	if errors.Is(err, daos.ErrNotFound) {
		c.String(http.StatusNotFound, "Wallet not found")
		return
	}
	if err != nil {
		internalError(c, err)
		return
	}
	c.String(http.StatusOK, wallet)
}

// cacheImage fetches an image from IPFS, converts and stores it, and returns its type.
// The work runs on the server context, not the request's: if the client gives up, the
// conversion still finishes and is cached for the next request, instead of being killed.
// It returns ctx.Err() if the client leaves first.
func (h *handlers) cacheImage(ctx context.Context, imageID string) (img.ImageType, error) {
	ch := imageFetches.DoChan(imageID, func() (any, error) {
		bg, cancel := context.WithTimeout(h.ctx, cacheTimeout)
		defer cancel()
		return h.Repo.ImageType(bg, imageID, ipfsGateway+url.PathEscape(imageID))
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(img.ImageType), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// getImageType answers the stored type of an image, fetching and caching it from IPFS first if needed.
func (h *handlers) getImageType(c *gin.Context) {
	imageID := c.Param("image_id")

	t, err := h.cacheImage(c.Request.Context(), imageID)
	if errors.Is(err, context.Canceled) {
		return // client went away; caching continues in the background
	}
	if errors.Is(err, repos.ErrImageUnavailable) {
		log.Printf("image type %s: %v", imageID, err)
		c.String(http.StatusNotFound, "Type not found")
		return
	}
	if err != nil {
		internalError(c, err)
		return
	}
	c.String(http.StatusOK, string(t))
}

// getImage serves an image, fetching and caching it from IPFS first if needed. Only SVG and WebP are stored, so only those are served.
func (h *handlers) getImage(c *gin.Context) {
	imageID := c.Param("image_id")
	ctx := c.Request.Context()

	data, err := h.Images.GetImage(ctx, imageID)
	if errors.Is(err, daos.ErrNotFound) || (err == nil && len(data) == 0) {
		// Not cached yet: fetch it from IPFS and store it, then read it back.
		_, ferr := h.cacheImage(ctx, imageID)
		if errors.Is(ferr, context.Canceled) {
			return // client went away; caching continues in the background
		}
		if errors.Is(ferr, repos.ErrImageUnavailable) {
			log.Printf("image %s: %v", imageID, ferr)
			c.String(http.StatusNotFound, "Image not found")
			return
		}
		if ferr != nil {
			internalError(c, ferr)
			return
		}
		data, err = h.Images.GetImage(ctx, imageID)
		if errors.Is(err, daos.ErrNotFound) || (err == nil && len(data) == 0) {
			c.String(http.StatusNotFound, "Image not found")
			return
		}
	}
	if err != nil {
		internalError(c, err)
		return
	}

	t, err := h.Images.GetImageType(ctx, imageID)
	if err != nil && !errors.Is(err, daos.ErrNotFound) {
		internalError(c, err)
		return
	}

	switch t {
	case img.Svg:
		c.Data(http.StatusOK, "image/svg+xml", data)
	case img.Webp:
		c.Data(http.StatusOK, "image/webp", data)
	default:
		c.String(http.StatusNotFound, "Image not found")
	}
}

// generate starts a render in the background and answers 202 at once. The app is told by push
// notification when it is done. A second request for the same wallet and type while one is
// running is ignored.
//
// Query: type=PNG|GIF (default PNG), discord=true to post it to the mashups channel.
func (h *handlers) generate(c *gin.Context) {
	wallet := strings.TrimSpace(c.Param("wallet_id"))
	if !walletRegex.MatchString(wallet) {
		c.String(http.StatusBadRequest, "Invalid wallet")
		return
	}

	typeName := strings.ToUpper(c.DefaultQuery("type", "PNG"))
	var dt download.Type
	switch typeName {
	case "PNG":
		dt = download.Png
	case "GIF":
		dt = download.Gif
	default:
		c.String(http.StatusBadRequest, "Invalid type")
		return
	}
	toDiscord := strings.EqualFold(c.Query("discord"), "true")

	// Lowercase only for de-duplication, so 0xAbC and 0xabc share one in-flight render.
	// The wallet itself is passed on exactly as sent: history is stored and looked up
	// under that string, and the app queries it in the same (checksummed) casing.
	key := strings.ToLower(wallet) + ":" + typeName
	if _, running := h.inFlight.LoadOrStore(key, struct{}{}); running {
		c.String(http.StatusAccepted, "Already generating")
		return
	}

	go h.runGeneration(key, wallet, dt, typeName, toDiscord)
	c.Status(http.StatusAccepted)
}

func (h *handlers) runGeneration(key, wallet string, dt download.Type, typeName string, toDiscord bool) {
	defer h.inFlight.Delete(key)
	defer func() {
		if r := recover(); r != nil {
			log.Printf("generate %s: panic: %v\n%s", key, r, debug.Stack())
		}
	}()

	ctx, cancel := context.WithTimeout(h.ctx, generateTimeout)
	defer cancel()

	var err error
	if toDiscord {
		err = h.Bot.PostMashup(ctx, dt, wallet)
	} else {
		_, err = h.Balancer.QueueComposite(ctx, wallet, img.Medium, dt)
	}
	if err != nil {
		log.Printf("generate failed for %s: %v", key, err)
		return
	}

	if err := h.Push.MashupReady(ctx, wallet, typeName); err != nil {
		log.Printf("failed to send FCM notification: %v", err)
	}
}
