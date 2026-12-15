package server

import (
	"context"
	"log"
	"mashi-go/services/server/cors"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"

	"mashi-go/data/db/daos"
	"mashi-go/data/repos"
	"mashi-go/services/balancer"
	"mashi-go/services/discord"
	"mashi-go/utils/push"
)

// Deps are the services the routes use.
type Deps struct {
	Users    *daos.UserDao
	Images   *daos.ImageDao
	History  *daos.HistoryDao
	Repo     *repos.ImageRepo
	Balancer *balancer.ImageBalancer
	Bot      *discord.Bot
	Push     *push.Notifier // may be nil: notifications are then skipped
}

type handlers struct {
	Deps
	ctx      context.Context // server lifetime; background generations stop when it is cancelled
	inFlight sync.Map        // "wallet:TYPE" -> struct{}: generations currently running
}

// SetupRouter registers all routes. ctx bounds background work started by requests.
//
// JSON: request bodies are decoded with encoding/json, which, like the old
// ignoreUnknownKeys setting, ignores fields the struct does not have.
func SetupRouter(ctx context.Context, d Deps) *gin.Engine {
	r := gin.Default()
	// Global middleware also runs for unmatched routes, so every preflight is answered.
	r.Use(cors.CorsMiddleware())

	h := &handlers{Deps: d, ctx: ctx}
	h.mashiRoutes(r)
	h.historyRoutes(r)
	h.notifyRoutes(r)
	h.walletRoutes(r)
	return r
}

// internalError logs err and answers 500.
func internalError(c *gin.Context, err error) {
	log.Printf("%s %s: %v", c.Request.Method, c.FullPath(), err)
	c.String(http.StatusInternalServerError, "Something went wrong")
}
