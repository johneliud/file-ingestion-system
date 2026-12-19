package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/thecodearcher/limen"
)

const coreBridgePluginName limen.PluginName = "core-bridge"

type coreBridge struct {
	core *limen.LimenCore
}

func (b *coreBridge) Name() limen.PluginName { return coreBridgePluginName }

func (b *coreBridge) Initialize(core *limen.LimenCore) error {
	b.core = core
	return nil
}

func (b *coreBridge) PluginHTTPConfig() limen.PluginHTTPConfig { return limen.PluginHTTPConfig{} }

func (b *coreBridge) RegisterRoutes(_ *limen.LimenHTTPCore, _ *limen.RouteBuilder) {}

func (b *coreBridge) ClearSessionCookie(w http.ResponseWriter) {
	if b == nil || b.core == nil {
		return
	}
	cookies := b.core.Cookies()
	cookies.DeleteSessionCookie(w)
}

func (b *coreBridge) createSession(ctx context.Context, r *http.Request, w http.ResponseWriter, authResult *limen.AuthenticationResult) (*limen.SessionResult, error) {
	if b == nil || b.core == nil {
		return nil, errors.New("session creation unavailable: core bridge is not initialized")
	}
	return b.core.CreateSession(ctx, r, w, authResult)
}
