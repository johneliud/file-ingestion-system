package http

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	// apiVersionHeader is the request header that selects the API version; HTTP header names are case-insensitive.
	apiVersionHeader = "API-Version"

	// supportedAPIVersion is the only version this API serves (owner-approved decision, issue #25).
	supportedAPIVersion = "1"
)

// apiVersion guards the application API endpoints: an unversioned request never reaches a handler, and it runs before requireAuth.
func apiVersion() gin.HandlerFunc {
	return func(c *gin.Context) {
		version := strings.TrimSpace(c.GetHeader(apiVersionHeader))
		if version == "" {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": "missing API version header"})
			return
		}
		if version != supportedAPIVersion {
			c.AbortWithStatusJSON(http.StatusNotAcceptable, gin.H{"error": "unsupported API version"})
			return
		}
	}
}
