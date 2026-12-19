package http

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

func logoutHandler(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, err := authenticator.Logout(c.Request.Context(), c.Request); err != nil {
			logger.Error("logout failed", "error", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "logout failed"})
			return
		}

		authenticator.ClearSessionCookie(c.Writer)
		c.Status(http.StatusNoContent)
	}
}
