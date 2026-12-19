package http

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	apiVersionHeader = "API-Version"

	supportedAPIVersion = "1"
)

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
