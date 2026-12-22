package http

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const registrationPassword = "correct horse battery staple"

func TestRegistrationRouteRequiresAuthenticator(t *testing.T) {
	engine := newTestEngine(t, func(ctx context.Context) error { return nil })

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/users", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d without an authenticator", recorder.Code, http.StatusNotFound)
	}
}

func decodeRegistrationResponse(t *testing.T, body io.Reader, target any) {
	t.Helper()

	if err := json.NewDecoder(body).Decode(target); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
}
