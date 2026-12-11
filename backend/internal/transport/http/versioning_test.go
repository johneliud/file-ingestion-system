package http

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestEveryAPIRouteAnswersNormallyWithTheSupportedVersion(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	// The serve helpers below all send API-Version: 1, exactly as a versioned client does.
	email := "api.version.every.route@example.com"

	register := serveRegistration(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`)
	if register.Code != http.StatusCreated {
		t.Fatalf("registration status = %d, want %d, body = %s", register.Code, http.StatusCreated, register.Body.String())
	}

	login := serveLogin(engine, `{"email":"`+email+`","password":"`+registrationPassword+`"}`)
	if login.Code != http.StatusCreated {
		t.Fatalf("login status = %d, want %d, body = %s", login.Code, http.StatusCreated, login.Body.String())
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d, want exactly the session cookie", len(cookies))
	}

	if recorder := serveCurrentUser(engine, cookies[0]); recorder.Code != http.StatusOK {
		t.Errorf("current user status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if recorder := serveCSRFToken(engine, cookies[0]); recorder.Code != http.StatusOK {
		t.Errorf("csrf token status = %d, want %d, body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if recorder := serveLogoutWithToken(engine, cookies[0], csrfToken(t, engine, cookies[0])); recorder.Code != http.StatusNoContent {
		t.Errorf("logout status = %d, want %d, body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
}

func TestEveryAPIRouteRejectsAMissingVersionHeader(t *testing.T) {
	// A present-but-empty value counts as missing, exactly as an absent header does.
	versions := []struct {
		name   string
		header func(*http.Request)
	}{
		{name: "absent header", header: func(*http.Request) {}},
		{name: "empty value", header: func(request *http.Request) { request.Header.Set(apiVersionHeader, "") }},
	}

	for _, route := range apiRoutes() {
		for _, version := range versions {
			t.Run(route.name+"/"+version.name, func(t *testing.T) {
				engine, _, _ := newLoginTestEngine(t)

				request := route.request(t, engine)
				version.header(request)

				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, request)

				if recorder.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
				}
				if got, want := recorder.Body.String(), `{"error":"missing API version header"}`; got != want {
					t.Errorf("body = %s, want %s", got, want)
				}
			})
		}
	}
}

func TestEveryAPIRouteRejectsUnsupportedVersions(t *testing.T) {
	versions := []struct {
		name  string
		value string
	}{
		{name: "version two", value: "2"},
		{name: "prefixed version", value: "v1"},
		{name: "non-numeric version", value: "abc"},
	}

	for _, route := range apiRoutes() {
		for _, version := range versions {
			t.Run(route.name+"/"+version.name, func(t *testing.T) {
				engine, _, _ := newLoginTestEngine(t)

				request := route.request(t, engine)
				request.Header.Set(apiVersionHeader, version.value)

				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, request)

				if recorder.Code != http.StatusNotAcceptable {
					t.Fatalf("status = %d, want %d, body = %s", recorder.Code, http.StatusNotAcceptable, recorder.Body.String())
				}
				if got, want := recorder.Body.String(), `{"error":"unsupported API version"}`; got != want {
					t.Errorf("body = %s, want %s", got, want)
				}
			})
		}
	}
}

func TestHealthEndpointsRemainExemptFromTheVersionHeader(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	for _, path := range []string{"/health/live", "/health/ready"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Errorf("%s status = %d, want %d without the header, body = %s", path, recorder.Code, http.StatusOK, recorder.Body.String())
		}
	}
}

func TestVersionCheckPrecedesAuthentication(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)
	_, cookie := registerAndLogin(t, engine, "version.before.auth@example.com")
	// The login cases below must reach the Origin guard, so their account exists and only a missing guard could turn them into a 201.
	registerLoginUser(t, engine, "version.before.login@example.com")
	loginBody := `{"email":"version.before.login@example.com","password":"` + registrationPassword + `"}`

	tests := []struct {
		name  string
		serve func() *http.Request
		want  int
		body  string
	}{
		{
			name: "no session, no version header",
			serve: func() *http.Request {
				return apiRouteRequest(http.MethodGet, "/auth/users/me", "")
			},
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name: "no session, unsupported version",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodGet, "/auth/users/me", "")
				request.Header.Set(apiVersionHeader, "2")
				return request
			},
			want: http.StatusNotAcceptable,
			body: `{"error":"unsupported API version"}`,
		},
		{
			name: "garbage session cookie, no version header",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodGet, "/auth/users/me", "")
				request.AddCookie(&http.Cookie{Name: "__Host-session", Value: "not-a-session"})
				return request
			},
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name: "valid session, missing version header",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodGet, "/auth/users/me", "")
				request.AddCookie(cookie)
				return request
			},
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name: "valid session, unsupported version",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodGet, "/auth/users/me", "")
				request.AddCookie(cookie)
				request.Header.Set(apiVersionHeader, "v1")
				return request
			},
			want: http.StatusNotAcceptable,
			body: `{"error":"unsupported API version"}`,
		},
		{
			name: "state-changing request, no token, no version header",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodDelete, "/auth/sessions/current", "")
				request.AddCookie(cookie)
				return request
			},
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name: "state-changing request, wrong token, no version header",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodDelete, "/auth/sessions/current", "")
				request.AddCookie(cookie)
				request.Header.Set(csrfTokenHeader, "not-the-issued-token")
				return request
			},
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name: "state-changing request, wrong token, unsupported version",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodDelete, "/auth/sessions/current", "")
				request.AddCookie(cookie)
				request.Header.Set(csrfTokenHeader, "not-the-issued-token")
				request.Header.Set(apiVersionHeader, "2")
				return request
			},
			want: http.StatusNotAcceptable,
			body: `{"error":"unsupported API version"}`,
		},
		{
			name: "login, disallowed origin, no version header",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodPost, "/auth/sessions", loginBody)
				request.Header.Set("Origin", "http://evil.example")
				return request
			},
			want: http.StatusBadRequest,
			body: `{"error":"missing API version header"}`,
		},
		{
			name: "login, disallowed origin, supported version",
			serve: func() *http.Request {
				request := apiRouteRequest(http.MethodPost, "/auth/sessions", loginBody)
				request.Header.Set("Origin", "http://evil.example")
				request.Header.Set(apiVersionHeader, supportedAPIVersion)
				return request
			},
			want: http.StatusForbidden,
			body: `{"error":"request rejected"}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, test.serve())

			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if got := recorder.Body.String(); got != test.body {
				t.Errorf("body = %s, want %s", got, test.body)
			}
			if setCookie := recorder.Header().Get("Set-Cookie"); setCookie != "" {
				t.Errorf("Set-Cookie = %q, want none on a rejected request", setCookie)
			}
		})
	}

	// The rejections above leave the session intact, so the guards still accept the same request once it presents the supported version and the issued token.
	logout := httptest.NewRecorder()
	request := apiRouteRequest(http.MethodDelete, "/auth/sessions/current", "")
	request.AddCookie(cookie)
	request.Header.Set(apiVersionHeader, supportedAPIVersion)
	request.Header.Set(csrfTokenHeader, csrfToken(t, engine, cookie))
	engine.ServeHTTP(logout, request)

	if logout.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d, want %d, body = %s", logout.Code, http.StatusNoContent, logout.Body.String())
	}
	if current := serveCurrentUser(engine, cookie); current.Code != http.StatusUnauthorized {
		t.Errorf("current user status = %d, want %d after the accepted logout, body = %s",
			current.Code, http.StatusUnauthorized, current.Body.String())
	}

	// A pre-session login answers normally under the supported version, so the version check does not disturb it.
	login := httptest.NewRecorder()
	loginRequest := apiRouteRequest(http.MethodPost, "/auth/sessions", loginBody)
	loginRequest.Header.Set(apiVersionHeader, supportedAPIVersion)
	engine.ServeHTTP(login, loginRequest)

	if login.Code != http.StatusCreated {
		t.Fatalf("login status = %d, want %d, body = %s", login.Code, http.StatusCreated, login.Body.String())
	}
}

func TestAPIVersionHeaderIsCaseInsensitive(t *testing.T) {
	engine, _, _ := newLoginTestEngine(t)

	for index, name := range []string{"API-Version", "api-version", "Api-Version"} {
		t.Run(name, func(t *testing.T) {
			request := apiRouteRequest(http.MethodPost, "/auth/users",
				`{"email":"api.version.case.`+fmt.Sprint(index)+`@example.com","password":"`+registrationPassword+`"}`)
			request.Header.Set(name, supportedAPIVersion)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusCreated {
				t.Errorf("status = %d, want %d, body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
			}
		})
	}
}

func TestAPIVersionMiddlewareDecidesBeforeTheHandler(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
		reached bool
		want    int
		body    string
	}{
		{name: "supported version", headers: map[string]string{"API-Version": "1"}, reached: true, want: http.StatusOK},
		{name: "surrounding whitespace", headers: map[string]string{"API-Version": " 1 "}, reached: true, want: http.StatusOK},
		{name: "lowercase header name", headers: map[string]string{"api-version": "1"}, reached: true, want: http.StatusOK},
		{name: "absent header", reached: false, want: http.StatusBadRequest, body: `{"error":"missing API version header"}`},
		{name: "present but empty", headers: map[string]string{"API-Version": ""}, want: http.StatusBadRequest, body: `{"error":"missing API version header"}`},
		{name: "whitespace only", headers: map[string]string{"API-Version": "   "}, want: http.StatusBadRequest, body: `{"error":"missing API version header"}`},
		{name: "version two", headers: map[string]string{"API-Version": "2"}, want: http.StatusNotAcceptable, body: `{"error":"unsupported API version"}`},
		{name: "prefixed version", headers: map[string]string{"API-Version": "v1"}, want: http.StatusNotAcceptable, body: `{"error":"unsupported API version"}`},
		{name: "non-numeric version", headers: map[string]string{"API-Version": "abc"}, want: http.StatusNotAcceptable, body: `{"error":"unsupported API version"}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			_, engine := gin.CreateTestContext(recorder)

			reached := false
			engine.Use(apiVersion())
			engine.GET("/probe", func(c *gin.Context) {
				reached = true
				c.Status(http.StatusOK)
			})

			engine.ServeHTTP(recorder, apiRouteRequestWithHeaders(http.MethodGet, "/probe", "", test.headers))

			if reached != test.reached {
				t.Errorf("handler reached = %t, want %t", reached, test.reached)
			}
			if recorder.Code != test.want {
				t.Errorf("status = %d, want %d, body = %s", recorder.Code, test.want, recorder.Body.String())
			}
			if test.body != "" && recorder.Body.String() != test.body {
				t.Errorf("body = %s, want %s", recorder.Body.String(), test.body)
			}
		})
	}
}

// apiRouteRequest builds a request for an application API route without any API-Version header.
func apiRouteRequest(method, path, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

// apiRouteRequestWithHeaders builds a request carrying the given headers verbatim, which also covers a present-but-empty value.
func apiRouteRequestWithHeaders(method, path, body string, headers map[string]string) *http.Request {
	request := apiRouteRequest(method, path, body)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}

// apiRoute is one versioned endpoint; the returned request carries the state a real client would send, minus the version header.
type apiRoute struct {
	name    string
	request func(*testing.T, *gin.Engine) *http.Request
}

// apiRoutes covers every application API endpoint the version middleware guards.
func apiRoutes() []apiRoute {
	credentials := func(email string) string {
		return `{"email":"` + email + `","password":"` + registrationPassword + `"}`
	}

	return []apiRoute{
		{
			name: "POST /auth/users",
			request: func(*testing.T, *gin.Engine) *http.Request {
				return apiRouteRequest(http.MethodPost, "/auth/users", credentials("api.version.users@example.com"))
			},
		},
		{
			name: "POST /auth/sessions",
			request: func(t *testing.T, engine *gin.Engine) *http.Request {
				registerLoginUser(t, engine, "api.version.sessions@example.com")
				return apiRouteRequest(http.MethodPost, "/auth/sessions", credentials("api.version.sessions@example.com"))
			},
		},
		{
			name: "DELETE /auth/sessions/current",
			request: func(t *testing.T, engine *gin.Engine) *http.Request {
				request := apiRouteRequest(http.MethodDelete, "/auth/sessions/current", "")
				request.AddCookie(sessionCookie(t, engine, "api.version.logout@example.com"))
				return request
			},
		},
		{
			name: "GET /auth/users/me",
			request: func(t *testing.T, engine *gin.Engine) *http.Request {
				request := apiRouteRequest(http.MethodGet, "/auth/users/me", "")
				request.AddCookie(sessionCookie(t, engine, "api.version.me@example.com"))
				return request
			},
		},
		{
			name: "GET /auth/csrf",
			request: func(t *testing.T, engine *gin.Engine) *http.Request {
				request := apiRouteRequest(http.MethodGet, "/auth/csrf", "")
				request.AddCookie(sessionCookie(t, engine, "api.version.csrf@example.com"))
				return request
			},
		},
	}
}

// sessionCookie registers the account and returns a fresh session cookie for it.
func sessionCookie(t *testing.T, engine *gin.Engine, email string) *http.Cookie {
	t.Helper()

	_, cookie := registerAndLogin(t, engine, email)
	return cookie
}
