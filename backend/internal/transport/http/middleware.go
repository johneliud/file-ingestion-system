package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

const unauthenticatedMessage = "authentication required"

type identity struct {
	ID    any    `json:"id"`
	Email string `json:"email"`
}

type requestSession struct {
	ID   string
	User identity
}

type sessionKey struct{}

func requireAuth(authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, ok := validateSession(c, authenticator); !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": unauthenticatedMessage})
		}
	}
}

func validateSession(c *gin.Context, authenticator *auth.Authenticator) (requestSession, bool) {
	if value, exists := c.Get(sessionKey{}); exists {
		if stored, ok := value.(requestSession); ok {
			return stored, true
		}
	}

	validated, err := authenticator.GetSession(c.Request)
	if err != nil || validated == nil || validated.User == nil || validated.Session == nil {
		return requestSession{}, false
	}
	id, ok := validated.Session.ID.(string)
	if !ok || id == "" {
		return requestSession{}, false
	}

	stored := requestSession{ID: id, User: identity{ID: validated.User.ID, Email: validated.User.Email}}
	c.Set(sessionKey{}, stored)
	return stored, true
}

// CurrentUser returns the identity stored by requireAuth for the current request.
func CurrentUser(c *gin.Context) (identity, bool) {
	value, exists := c.Get(sessionKey{})
	if !exists {
		return identity{}, false
	}
	session, ok := value.(requestSession)
	return session.User, ok
}

func currentUserHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		user, ok := CurrentUser(c)
		if !ok {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
			return
		}

		c.JSON(http.StatusOK, user)
	}
}
