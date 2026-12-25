package registrytest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Response is a recorded response that knows which request it answers, so that
// failures say what was requested.
type Response struct {
	*httptest.ResponseRecorder
	request string
}

func requestURI(req *http.Request) string {
	if req.RequestURI != "" {
		return req.RequestURI
	}
	// http.NewRequest leaves RequestURI empty, unlike httptest.NewRequest.
	return req.URL.RequestURI()
}

// Do runs req against handler and returns a Response that names the request in
// failure messages.
func Do(handler http.Handler, req *http.Request) *Response {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return &Response{
		ResponseRecorder: rec,
		request:          fmt.Sprintf("%s %s", req.Method, requestURI(req)),
	}
}

// String describes the request and the response, for use in failure messages:
//
//	t.Errorf("%s, want a private file", rec)
func (r *Response) String() string {
	return fmt.Sprintf("%s: got %d %q", r.request, r.Code, r.Body.String())
}

// ExpectStatus stops the test if the response has another status.
func (r *Response) ExpectStatus(t testing.TB, status int) {
	t.Helper()
	if r.Code != status {
		t.Fatalf("%s, want %d", r, status)
	}
}

// ExpectResponse stops the test if the response has another status or body.
func (r *Response) ExpectResponse(t testing.TB, status int, body string) {
	t.Helper()
	if r.Code != status || r.Body.String() != body {
		t.Fatalf("%s, want %d %q", r, status, body)
	}
}

// DecodeJSON returns the decoded body. It stops the test if the status is not
// 200 or the body is not valid JSON for T.
func DecodeJSON[T any](t testing.TB, r *Response) T {
	t.Helper()
	r.ExpectStatus(t, http.StatusOK)
	var v T
	if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
		t.Fatalf("%s, want valid JSON: %v", r, err)
	}
	return v
}
