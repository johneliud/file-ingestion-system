package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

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

func apiRouteRequest(method, path, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func apiRouteRequestWithHeaders(method, path, body string, headers map[string]string) *http.Request {
	request := apiRouteRequest(method, path, body)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request
}
