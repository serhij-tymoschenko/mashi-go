package cors

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// allowedOrigins are the browser origins that may call the API.
var allowedOrigins = map[string]bool{
	"https://katzemon.com":                         true,
	"https://mash-it.io":                           true,
	"https://www.mash-it.io":                       true,
	"https://avatar-artists-guild-dev.web.app":     true,
	"https://www.avatar-artists-guild-dev.web.app": true,
	"http://localhost:3000":                        true,
	"http://localhost:5173":                        true,
}

var allowedMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodPost:    true,
	http.MethodOptions: true,
	http.MethodHead:    true,
}

const allowedMethodsHeader = "GET, POST, OPTIONS, HEAD"

// corsMiddleware works like the Ktor CORS plugin it replaces:
//   - requests without an Origin header (apps, servers, curl) pass through untouched;
//   - an Origin that is neither listed nor the server's own origin gets 403;
//   - preflights are answered here with any requested headers allowed, credentials included.
func CorsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" {
			c.Next()
			return
		}
		if !allowedOrigins[origin] && !isSameOrigin(c.Request, origin) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}

		h := c.Writer.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Add("Vary", "Origin")

		reqMethod := c.GetHeader("Access-Control-Request-Method")
		if c.Request.Method != http.MethodOptions || reqMethod == "" {
			c.Next() // an actual request
			return
		}

		// Preflight.
		h.Add("Vary", "Access-Control-Request-Method")
		h.Add("Vary", "Access-Control-Request-Headers")
		if !allowedMethods[strings.ToUpper(reqMethod)] {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		h.Set("Access-Control-Allow-Methods", allowedMethodsHeader)
		if reqHeaders := c.GetHeader("Access-Control-Request-Headers"); reqHeaders != "" {
			h.Set("Access-Control-Allow-Headers", reqHeaders)
		}
		c.AbortWithStatus(http.StatusOK)
	}
}

// isSameOrigin reports whether origin is this server itself (Ktor's allowSameOrigin).
func isSameOrigin(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}
