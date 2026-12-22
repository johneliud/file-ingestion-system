package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestLogoutRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := serveLogout(engine, nil)
	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}

func serveLogout(engine *gin.Engine, cookie *http.Cookie) *httptest.ResponseRecorder {
	return serveLogoutWithToken(engine, cookie, "")
}

func serveLogoutWithToken(engine *gin.Engine, cookie *http.Cookie, token string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/auth/sessions/current", nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	request.Header.Set(csrfTokenHeader, token)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)
	return recorder
}
