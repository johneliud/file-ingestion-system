package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/thecodearcher/limen"
)

// coreBridgePluginName must be unique among the registered plugins; Limen keys its plugin map by this name.
const coreBridgePluginName limen.PluginName = "core-bridge"

// coreBridge captures the *LimenCore Limen passes to plugins: limen.Limen exposes GetSession but not CreateSession, and Plugin.Initialize is Limen's supported extension point, so login uses the official session-creation path instead of forking Limen.
type coreBridge struct {
	core *limen.LimenCore
}

func (b *coreBridge) Name() limen.PluginName { return coreBridgePluginName }

func (b *coreBridge) Initialize(core *limen.LimenCore) error {
	b.core = core
	return nil
}

// PluginHTTPConfig returns an empty config: the bridge exposes no HTTP surface.
func (b *coreBridge) PluginHTTPConfig() limen.PluginHTTPConfig { return limen.PluginHTTPConfig{} }

// RegisterRoutes is a no-op: this package never mounts Limen.Handler().
func (b *coreBridge) RegisterRoutes(_ *limen.LimenHTTPCore, _ *limen.RouteBuilder) {}

// ClearSessionCookie writes Limen's session-deletion cookie; nil-safe because a nil bridge marks an uninitialized extension point.
func (b *coreBridge) ClearSessionCookie(w http.ResponseWriter) {
	if b == nil || b.core == nil {
		return
	}
	// cookieManager is unexported, so its type is inferred.
	cookies := b.core.Cookies()
	cookies.DeleteSessionCookie(w)
}

// createSession delegates to LimenCore.CreateSession, which runs the registered session guards and the approved session store.
func (b *coreBridge) createSession(ctx context.Context, r *http.Request, w http.ResponseWriter, authResult *limen.AuthenticationResult) (*limen.SessionResult, error) {
	if b == nil || b.core == nil {
		return nil, errors.New("session creation unavailable: core bridge is not initialized")
	}
	return b.core.CreateSession(ctx, r, w, authResult)
}
