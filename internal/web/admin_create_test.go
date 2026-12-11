package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestAdminCreateUserErrors: a refused create answers with the message alone,
// which the Add User form shows. A database failure must not be reported as a
// taken username.
func TestAdminCreateUserErrors(t *testing.T) {
	srv, _ := setupTestServer(t)
	create := func(username, password string) *httptest.ResponseRecorder {
		form := url.Values{"username": {username}, "password": {password}, "role": {"reader"}}
		req := httptest.NewRequest(http.MethodPost, "/admin/users", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		srv.handleAdminCreateUser(w, req)
		return w
	}
	check := func(step string, w *httptest.ResponseRecorder, code int, body string) {
		t.Helper()
		if w.Code != code || strings.TrimSpace(w.Body.String()) != body {
			t.Errorf("%s: got %d %.80q, want %d %q", step, w.Code, w.Body.String(), code, body)
		}
	}

	if w := create("bob", "secret"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "bob") {
		t.Fatalf("create: got %d %.80q, want 200 and the updated table", w.Code, w.Body.String())
	}
	check("duplicate", create("bob", "secret"), http.StatusUnprocessableEntity, "Username already exists")
	check("missing password", create("eve", ""), http.StatusUnprocessableEntity, "Username and password are required")

	srv.store.Close()
	check("database failure", create("eve", "secret"), http.StatusInternalServerError, "internal error")
}
