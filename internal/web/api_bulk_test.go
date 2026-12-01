package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/fabienpiette/schedule-containers/internal/auth"
	"github.com/fabienpiette/schedule-containers/internal/models"
)

// postBulk calls one bulk handler directly through a local router.
func postBulk(t *testing.T, h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Post("/bulk", h)
	req := httptest.NewRequest(http.MethodPost, "/bulk", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decodeBulk(t *testing.T, w *httptest.ResponseRecorder) bulkResult {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", w.Code, w.Body.String())
	}
	var res bulkResult
	if err := json.NewDecoder(w.Body).Decode(&res); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return res
}

func idsJSON(ids ...string) string {
	b, _ := json.Marshal(bulkRequest{IDs: ids})
	return string(b)
}

func newSchedule(t *testing.T, srv *Server, name string, enabled bool) string {
	t.Helper()
	s, err := srv.store.CreateSchedule(context.Background(), &models.Schedule{
		ContainerName: name, StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s.ID
}

func newStack(t *testing.T, srv *Server, name string, enabled bool) string {
	t.Helper()
	s, err := srv.store.CreateStack(context.Background(), &models.Stack{
		Name: name, StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s.ID
}

func TestBulkDeleteSchedules_Mixed(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	a := newSchedule(t, srv, "a", true)
	b := newSchedule(t, srv, "b", true)

	res := decodeBulk(t, postBulk(t, srv.apiBulkDeleteSchedules, idsJSON(a, "missing", b, a)))

	if !slices.Equal(res.Succeeded, []string{a, b}) {
		t.Errorf("succeeded = %v, want [%s %s]", res.Succeeded, a, b)
	}
	want := []bulkFailure{{ID: "missing", Error: "not found"}}
	if !slices.Equal(res.Failed, want) {
		t.Errorf("failed = %v, want %v", res.Failed, want)
	}
	for _, id := range []string{a, b} {
		if _, err := srv.store.GetSchedule(context.Background(), id); err == nil {
			t.Errorf("schedule %s still in store", id)
		}
	}
}

func TestBulkDisableSchedules_Idempotent(t *testing.T) {
	srv, mock, _ := setupTestServerWithOnDemand(t)
	on := newSchedule(t, srv, "on", true)
	off := newSchedule(t, srv, "off", false)

	res := decodeBulk(t, postBulk(t, srv.apiBulkDisableSchedules, idsJSON(on, off)))

	if !slices.Equal(res.Succeeded, []string{on, off}) || len(res.Failed) != 0 {
		t.Fatalf("result = %+v", res)
	}
	for _, id := range []string{on, off} {
		got, _ := srv.store.GetSchedule(context.Background(), id)
		if got.Enabled {
			t.Errorf("schedule %s still enabled", id)
		}
		if _, ok := mock.schedules[id]; ok {
			t.Errorf("schedule %s still registered", id)
		}
	}
}

func TestBulkEnableSchedules(t *testing.T) {
	srv, mock, _ := setupTestServerWithOnDemand(t)
	a := newSchedule(t, srv, "a", false)

	res := decodeBulk(t, postBulk(t, srv.apiBulkEnableSchedules, idsJSON(a)))

	if !slices.Equal(res.Succeeded, []string{a}) {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := mock.schedules[a]; !ok {
		t.Error("enabled schedule not registered")
	}
}

func TestBulkEnableStacks(t *testing.T) {
	srv, mock, _ := setupTestServerWithOnDemand(t)
	a := newStack(t, srv, "a", false)
	b := newStack(t, srv, "b", false)

	res := decodeBulk(t, postBulk(t, srv.apiBulkEnableStacks, idsJSON(a, b)))

	if !slices.Equal(res.Succeeded, []string{a, b}) {
		t.Fatalf("result = %+v", res)
	}
	for _, id := range []string{a, b} {
		got, _ := srv.store.GetStack(context.Background(), id)
		if !got.Enabled {
			t.Errorf("stack %s not enabled", id)
		}
		if !slices.Contains(mock.stacksAdded, id) {
			t.Errorf("stack %s not registered", id)
		}
	}
}

func TestBulkDisableStacks(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	a := newStack(t, srv, "a", true)

	res := decodeBulk(t, postBulk(t, srv.apiBulkDisableStacks, idsJSON(a)))

	if !slices.Equal(res.Succeeded, []string{a}) {
		t.Fatalf("result = %+v", res)
	}
	got, _ := srv.store.GetStack(context.Background(), a)
	if got.Enabled {
		t.Error("stack still enabled")
	}
}

func TestBulkDeleteStacks(t *testing.T) {
	srv, _, spy := setupTestServerWithOnDemand(t)
	a := newStack(t, srv, "a", true)
	b := newStack(t, srv, "b", true)

	res := decodeBulk(t, postBulk(t, srv.apiBulkDeleteStacks, idsJSON(a, b)))

	if !slices.Equal(res.Succeeded, []string{a, b}) {
		t.Fatalf("result = %+v", res)
	}
	for _, id := range []string{a, b} {
		if _, err := srv.store.GetStack(context.Background(), id); err == nil {
			t.Errorf("stack %s still in store", id)
		}
		if !slices.Contains(spy.stacksRemoved, id) {
			t.Errorf("stack %s on-demand tracker not removed", id)
		}
	}
}

func TestBulk_EmptyIDs(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	for _, body := range []string{`{"ids":[]}`, `{}`, `not json`} {
		w := postBulk(t, srv.apiBulkDeleteSchedules, body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400", body, w.Code)
		}
	}
}

func TestBulkResult_EmptySlicesNotNull(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	w := postBulk(t, srv.apiBulkDisableSchedules, idsJSON("x"))
	if !strings.Contains(w.Body.String(), `"succeeded":[]`) {
		t.Errorf("body = %s, want succeeded:[]", w.Body.String())
	}
}

// TestBulkRoutes_RoleEnforcement goes through the real router so it also
// checks that each route sits in the right role group.
func TestBulkRoutes_RoleEnforcement(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	ctx := context.Background()

	session := func(name string, role models.Role) string {
		hash, _ := auth.HashPassword("pass")
		u, err := srv.store.CreateUser(ctx, &models.User{Username: name, PasswordHash: hash, Role: role})
		if err != nil {
			t.Fatal(err)
		}
		token, _ := auth.GenerateToken()
		now := time.Now().UTC()
		if err := srv.store.CreateSession(ctx, &models.Session{Token: token, UserID: u.ID, ExpiresAt: now.Add(time.Hour), CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		return token
	}
	admin := session("admin", models.RoleAdmin)
	writer := session("writer", models.RoleWriter)
	id := newSchedule(t, srv, "app", true)

	cases := []struct {
		token, path string
		want        int
	}{
		{writer, "/api/schedules/bulk-disable", http.StatusOK},
		{writer, "/api/stacks/bulk-enable", http.StatusOK},
		{writer, "/api/schedules/bulk-delete", http.StatusForbidden},
		{writer, "/api/stacks/bulk-delete", http.StatusForbidden},
		{admin, "/api/schedules/bulk-delete", http.StatusOK},
		{admin, "/api/stacks/bulk-delete", http.StatusOK},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(idsJSON(id)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "session_token", Value: c.token})
		w := httptest.NewRecorder()
		srv.httpServer.Handler.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s with role token: status = %d, want %d", c.path, w.Code, c.want)
		}
	}
}
