package http

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

// loginHandler authenticates an {"email", "password"} request and creates a
// session. A success answers 201 with the session cookie set and a flat
// {"id", "email"} body; the session token travels only in the cookie, never in
// the body. Every credential failure answers the same 401 so a caller cannot
// tell an unknown email from a wrong password. Input problems answer 422 and
// unexpected failures a generic 500 whose details stay in the server logs.
func loginHandler(logger *slog.Logger, authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		var request struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := c.ShouldBindJSON(&request); err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid request body"})
			return
		}

		result, user, err := authenticator.Login(c.Request.Context(), c.Request, c.Writer, request.Email, request.Password)
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrInvalidCredentials):
				c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid credentials"})
			case errors.Is(err, auth.ErrInvalidInput):
				c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			default:
				logger.Error("login failed", "error", err)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "login failed"})
			}
			return
		}

		// Never answer 201 without the session cookie.
		if result == nil || result.Cookie == nil {
			logger.Error("login produced no session cookie")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "login failed"})
			return
		}

		http.SetCookie(c.Writer, result.Cookie)
		c.JSON(http.StatusCreated, gin.H{"id": user.ID, "email": user.Email})
	}
}
