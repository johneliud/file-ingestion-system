package http

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

const (
	csrfTokenHeader = "X-CSRF-Token"

	csrfTokenField = "csrf_token"

	rejectedMessage = "request rejected"
)

var safeMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodHead:    true,
	http.MethodOptions: true,
}

func requireCSRFToken(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		if safeMethods[c.Request.Method] {
			return
		}

		established, ok := validateSession(c, authenticator)
		if !ok {
			return
		}

		valid, err := authenticator.ValidateCSRFToken(c.Request.Context(), established.ID, c.GetHeader(csrfTokenHeader))
		if err != nil {
			logger.Error("csrf token validation failed", "error", err)
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": rejectedMessage})
			return
		}
		if !valid {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": rejectedMessage})
		}
	}
}

func requireOrigin(baseURL string) gin.HandlerFunc {
	allowed := originOf(baseURL)

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin == "" || origin == allowed {
			return
		}

		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": rejectedMessage})
	}
}

func originOf(baseURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func csrfTokenHandler(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		established, ok := validateSession(c, authenticator)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": unauthenticatedMessage})
			return
		}

		token, err := authenticator.IssueCSRFToken(c.Request.Context(), established.ID)
		if err != nil {
			logger.Error("csrf token issue failed", "error", err)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": unauthenticatedMessage})
			return
		}

		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{csrfTokenField: token})
	}
}
