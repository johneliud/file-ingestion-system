package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/johneliud/file-ingestion-system/backend/internal/platform/auth"
)

// unauthenticatedMessage answers every session failure identically, so a caller cannot tell a missing, invalid, expired, or revoked session apart.
const unauthenticatedMessage = "authentication required"

// identity is the subset of a user that handlers see: the raw *limen.User carries the Argon2id password hash, which must never reach a handler or a response.
type identity struct {
	ID    any    `json:"id"`
	Email string `json:"email"`
}

// identityKey is an unexported type so no other package can read or overwrite the stored identity.
type identityKey struct{}

// requireAuth validates the session cookie against the persisted sessions; it neither sets nor clears a cookie.
func requireAuth(authenticator *auth.Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		validated, err := authenticator.GetSession(c.Request)
		// A validated session without a user is an unforeseen failure, not a session state to distinguish.
		if err != nil || validated == nil || validated.User == nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": unauthenticatedMessage})
			return
		}

		c.Set(identityKey{}, identity{ID: validated.User.ID, Email: validated.User.Email})
	}
}

// CurrentUser returns the identity stored by requireAuth for the current request.
func CurrentUser(c *gin.Context) (identity, bool) {
	value, exists := c.Get(identityKey{})
	if !exists {
		return identity{}, false
	}
	user, ok := value.(identity)
	return user, ok
}

// currentUserHandler answers the authenticated user's own resource, the only resource a session can protect today.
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
