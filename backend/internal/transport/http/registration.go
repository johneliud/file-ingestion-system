package http

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

// registerHandler creates a user account from an {"email", "password"}
// request. Validation failures are reported with their client-safe message;
// unexpected failures are logged and answered with a generic message.
func registerHandler(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		var request struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := c.ShouldBindJSON(&request); err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid request body"})
			return
		}

		user, err := authenticator.Register(c.Request.Context(), request.Email, request.Password)
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrDuplicateEmail):
				c.JSON(http.StatusConflict, gin.H{"error": "email already exists"})
			case errors.Is(err, auth.ErrInvalidInput):
				c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			default:
				logger.Error("registration failed", "error", err)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "registration failed"})
			}
			return
		}

		c.JSON(http.StatusCreated, gin.H{"id": user.ID, "email": user.Email})
	}
}
