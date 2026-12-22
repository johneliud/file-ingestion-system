package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoginRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/sessions",
		strings.NewReader(`{"email":"user@example.com","password":"`+registrationPassword+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}
