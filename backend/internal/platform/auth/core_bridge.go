package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/thecodearcher/limen"
)

// coreBridgePluginName must be unique among the registered plugins; Limen
// keys its plugin map by this name.
const coreBridgePluginName limen.PluginName = "core-bridge"

// coreBridge is a minimal limen.Plugin that captures the *LimenCore Limen
// passes to plugins during initialization.
//
// The exported limen.Limen type exposes GetSession, RevokeSession and
// friends, but not CreateSession; only *LimenCore has it. Limen hands the core
// to plugins through Plugin.Initialize, which is the library's supported
// extension point, so login can use the official session-creation path
// (registered session guards, the official opaque session manager, and the
// approved custom session store) without forking or reimplementing Limen.
type coreBridge struct {
	core *limen.LimenCore
}

// Name implements limen.Plugin.
func (b *coreBridge) Name() limen.PluginName { return coreBridgePluginName }

// Initialize implements limen.Plugin and captures the Limen core.
func (b *coreBridge) Initialize(core *limen.LimenCore) error {
	b.core = core
	return nil
}

// PluginHTTPConfig implements limen.Plugin and returns an empty config: the
// bridge exposes no HTTP surface of its own.
func (b *coreBridge) PluginHTTPConfig() limen.PluginHTTPConfig { return limen.PluginHTTPConfig{} }

// RegisterRoutes implements limen.Plugin as a documented no-op: this package
// never mounts Limen.Handler(), so Limen never asks the bridge to register
// routes.
func (b *coreBridge) RegisterRoutes(_ *limen.LimenHTTPCore, _ *limen.RouteBuilder) {}

// createSession delegates to LimenCore.CreateSession, the official entry point
// that runs registered SessionCreateGuards and stores the session through the
// configured session manager and store. It fails when the bridge was not
// initialized.
func (b *coreBridge) createSession(ctx context.Context, r *http.Request, w http.ResponseWriter, authResult *limen.AuthenticationResult) (*limen.SessionResult, error) {
	if b == nil || b.core == nil {
		return nil, errors.New("session creation unavailable: core bridge is not initialized")
	}
	return b.core.CreateSession(ctx, r, w, authResult)
}
