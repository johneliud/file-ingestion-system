package http

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
)

// liveHandler reports that the API process is running. It never touches the
// database so that a database outage does not mark the process as dead.
func liveHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "alive"})
	}
}

// readyHandler reports whether the API process can serve traffic by checking
// database connectivity. Failures are logged but never returned to the client.
func readyHandler(logger *slog.Logger, check ReadinessCheck) gin.HandlerFunc {
	return func(c *gin.Context) {
		if check == nil {
			logger.Error("readiness check is not configured")
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not ready"})
			return
		}

		ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
		defer cancel()

		if err := check(ctx); err != nil {
			logger.Warn("readiness check failed", "error", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not ready"})
			return
		}

		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	}
}
