package http

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

// logoutHandler revokes the current session and always clears the session cookie: an absent or already revoked session answers 204 as well, so logout stays idempotent and leaks nothing about the session state.
func logoutHandler(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		// The revoked flag is not reported: both outcomes answer 204.
		if _, err := authenticator.Logout(c.Request.Context(), c.Request); err != nil {
			logger.Error("logout failed", "error", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "logout failed"})
			return
		}

		authenticator.ClearSessionCookie(c.Writer)
		c.Status(http.StatusNoContent)
	}
}
