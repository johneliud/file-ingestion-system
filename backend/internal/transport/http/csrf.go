package http

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

// csrfTokenHeader is the request header that carries the synchronizer token; HTTP header names are case-insensitive.
const csrfTokenHeader = "X-CSRF-Token"

// csrfTokenField is the response field carrying the raw synchronizer token.
const csrfTokenField = "csrf_token"

// rejectedMessage answers every CSRF and Origin failure identically, so a caller cannot tell a session, token, or Origin rejection apart.
const rejectedMessage = "request rejected"

// safeMethods never modify state, so the synchronizer token is not required on them.
var safeMethods = map[string]bool{
	http.MethodGet:     true,
	http.MethodHead:    true,
	http.MethodOptions: true,
}

// requireCSRFToken enforces the per-session synchronizer token on state-changing requests; validation is constant time inside auth.ValidateCSRFToken.
func requireCSRFToken(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		if safeMethods[c.Request.Method] {
			return
		}

		established, ok := validateSession(c, authenticator)
		// A request with no valid session carries nothing to forge with, so requireAuth or the handler answers instead.
		if !ok {
			return
		}

		valid, err := authenticator.ValidateCSRFToken(c.Request.Context(), established.ID, c.GetHeader(csrfTokenHeader))
		// A store failure answers like a mismatch, so only this log line keeps one visible to the operator.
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

// requireOrigin guards a pre-session state-changing request: an Origin header that is present must name the configured base URL, while an absent one is accepted because only browsers send it and non-browser clients never do.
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

// originOf reduces the configured base URL to the scheme and host of an Origin header; an unusable configuration leaves no origin allowed.
func originOf(baseURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

// csrfTokenHandler issues a fresh synchronizer token for the authenticated session, replacing the placeholder hash written at login.
func csrfTokenHandler(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		established, ok := validateSession(c, authenticator)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": unauthenticatedMessage})
			return
		}

		token, err := authenticator.IssueCSRFToken(c.Request.Context(), established.ID)
		// The generic 401 hides why the issue failed, so the log line carries it for the operator.
		if err != nil {
			logger.Error("csrf token issue failed", "error", err)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": unauthenticatedMessage})
			return
		}

		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, gin.H{csrfTokenField: token})
	}
}
