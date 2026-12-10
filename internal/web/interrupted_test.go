package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fabienpiette/schedule-containers/internal/models"
	"github.com/fabienpiette/schedule-containers/internal/store"
)

// sendFunc sends a request as an admin through the real router.
type sendFunc func(ctx context.Context, method, path, body string) *httptest.ResponseRecorder

// serverWithAdmin returns a test server on a database file the test can reach,
// and a function sending requests through the real router as an admin.
func serverWithAdmin(t *testing.T) (*Server, *mockSchedulerService, *spyOnDemand, string, sendFunc) {
	t.Helper()
	srv, mock, spy := setupTestServerWithOnDemand(t)
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv.store = db

	ctx, now := context.Background(), time.Now().UTC()
	user, err := db.CreateUser(ctx, &models.User{Username: "admin", PasswordHash: "x", Role: models.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, &models.Session{Token: "tok", UserID: user.ID, ExpiresAt: now.Add(time.Hour), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	send := func(ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "session_token", Value: "tok"})
		w := httptest.NewRecorder()
		srv.httpServer.Handler.ServeHTTP(w, req)
		return w
	}
	return srv, mock, spy, path, send
}

// blockDeletes makes every DELETE on a table fail, while reads keep working.
func blockDeletes(t *testing.T, path, table string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER block_" + table + " BEFORE DELETE ON " + table + " BEGIN SELECT RAISE(ABORT, 'blocked'); END"); err != nil {
		t.Fatal(err)
	}
}

// TestClientDisconnectDoesNotInterruptChanges: once the server has the request,
// a browser going away must not stop a change halfway (issue #13).
func TestClientDisconnectDoesNotInterruptChanges(t *testing.T) {
	srv, mock, _, _, send := serverWithAdmin(t)
	ctx := context.Background()
	gone, cancel := context.WithCancel(ctx)
	cancel()

	tag, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "t", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})
	path := "/api/tags/" + tag.ID
	check := func(step string, wantCount int, wantStop string, wantEnabled bool) {
		t.Helper()
		scheds, _ := srv.store.ListSchedulesByTag(ctx, tag.ID)
		if len(scheds) != wantCount {
			t.Fatalf("%s: %d schedules, want %d", step, len(scheds), wantCount)
		}
		for _, s := range scheds {
			if s.StopCron != wantStop || s.Enabled != wantEnabled {
				t.Errorf("%s: %s has stop %q enabled %v, want %q %v", step, s.ContainerName, s.StopCron, s.Enabled, wantStop, wantEnabled)
			}
			if (mock.schedules[s.ID] != nil) != wantEnabled {
				t.Errorf("%s: %s registered = %v, want %v", step, s.ContainerName, !wantEnabled, wantEnabled)
			}
		}
	}

	send(gone, http.MethodPost, path+"/containers", `{"containers":["a","b","c"]}`)
	check("apply", 3, "0 18 * * *", true)
	send(gone, http.MethodPut, path, `{"name":"t","stop_cron":"0 20 * * *","enabled":true}`)
	check("update", 3, "0 20 * * *", true)
	send(gone, http.MethodPost, path+"/toggle", "")
	check("toggle", 3, "0 20 * * *", false)
	send(gone, http.MethodDelete, path, "")
	check("delete", 0, "", false)
	if _, err := srv.store.GetTag(ctx, tag.ID); err == nil {
		t.Error("tag still in store")
	}
}

// TestFailedDeleteKeepsSchedulesRunning: if the database refuses the delete,
// the entry stays visible, so it must keep firing too (issue #13).
func TestFailedDeleteKeepsSchedulesRunning(t *testing.T) {
	srv, mock, spy, path, send := serverWithAdmin(t)
	ctx := context.Background()

	tag, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "t", StopCron: "0 18 * * *", Enabled: true})
	send(ctx, http.MethodPost, "/api/tags/"+tag.ID+"/containers", `{"containers":["a"]}`)
	stack, _ := srv.store.CreateStack(ctx, &models.Stack{Name: "s", StopCron: "0 18 * * *", Enabled: true})
	blockDeletes(t, path, "tags")
	blockDeletes(t, path, "stacks")

	if w := send(ctx, http.MethodDelete, "/api/tags/"+tag.ID, ""); w.Code != http.StatusInternalServerError {
		t.Errorf("delete tag: got %d, want 500", w.Code)
	}
	scheds, _ := srv.store.ListSchedulesByTag(ctx, tag.ID)
	if len(scheds) != 1 || mock.schedules[scheds[0].ID] == nil {
		t.Errorf("tag schedule no longer stored and registered: %v", scheds)
	}

	if w := send(ctx, http.MethodDelete, "/api/stacks/"+stack.ID, ""); w.Code != http.StatusInternalServerError {
		t.Errorf("delete stack: got %d, want 500", w.Code)
	}
	if len(mock.stacksRemoved) != 0 || len(spy.stacksRemoved) != 0 {
		t.Errorf("stack unregistered although still stored: cron %v, on-demand %v", mock.stacksRemoved, spy.stacksRemoved)
	}
}

// TestDeletingTagStopsOnDemandTracking: a tag's schedules can have
// wake-on-access; removing them must stop the idle tracker as well.
func TestDeletingTagStopsOnDemandTracking(t *testing.T) {
	srv, _, spy, _, send := serverWithAdmin(t)
	ctx := context.Background()
	tag, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "t", StopCron: "0 18 * * *", Enabled: true})
	for _, name := range []string{"a", "b"} {
		srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: name, StopCron: "0 18 * * *", Enabled: true, TagID: &tag.ID, OnDemandEnabled: true, OnDemandURL: "http://x"})
	}
	send(ctx, http.MethodDelete, "/api/tags/"+tag.ID+"/containers/a", "")
	if got := strings.Join(spy.unwatched, ","); got != "a" {
		t.Errorf("after removing the tag from a: unwatched %q, want a", got)
	}
	send(ctx, http.MethodDelete, "/api/tags/"+tag.ID, "")
	if got := strings.Join(spy.unwatched, ","); got != "a,b" {
		t.Errorf("after deleting the tag: unwatched %q, want a,b", got)
	}
	if w := send(ctx, http.MethodDelete, "/api/tags/"+tag.ID, ""); w.Code != http.StatusNotFound {
		t.Errorf("deleting an unknown tag: got %d, want 404", w.Code)
	}
}

// TestOnDemandTrackingMovesToRemainingSchedule: tracking is kept per container,
// so when one of two wake-on-access schedules goes away, the other must be
// tracked instead. With none left, tracking just stops.
func TestOnDemandTrackingMovesToRemainingSchedule(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		drop func(send sendFunc, tagID, schedID string)
	}{
		{"delete tag", func(send sendFunc, tagID, _ string) {
			send(ctx, http.MethodDelete, "/api/tags/"+tagID, "")
		}},
		{"remove tag from container", func(send sendFunc, tagID, _ string) {
			send(ctx, http.MethodDelete, "/api/tags/"+tagID+"/containers/app", "")
		}},
		{"delete schedule", func(send sendFunc, _, schedID string) {
			send(ctx, http.MethodDelete, "/api/schedules/"+schedID, "")
		}},
		{"turn off wake-on-access", func(send sendFunc, _, schedID string) {
			send(ctx, http.MethodPut, "/api/schedules/"+schedID, `{"container_name":"app","stop_cron":"0 18 * * *","enabled":true}`)
		}},
	} {
		srv, _, spy, _, send := serverWithAdmin(t)
		tag, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "t", StopCron: "0 18 * * *", Enabled: true})
		tagged, _ := srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: "app", StopCron: "0 18 * * *", Enabled: true, TagID: &tag.ID, OnDemandEnabled: true, OnDemandURL: "http://x"})
		other, _ := srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: "app", Enabled: true, OnDemandEnabled: true, OnDemandURL: "http://y"})

		tc.drop(send, tag.ID, tagged.ID)
		if len(spy.unwatched) != 1 || len(spy.watched) != 1 || spy.watched[0] != other.ID {
			t.Errorf("%s: unwatched %v, watched %v; want the other schedule %s tracked", tc.name, spy.unwatched, spy.watched, other.ID)
		}
		send(ctx, http.MethodDelete, "/api/schedules/"+other.ID, "")
		if len(spy.unwatched) != 2 || len(spy.watched) != 1 {
			t.Errorf("%s, then delete the other: unwatched %v, watched %v; want tracking stopped", tc.name, spy.unwatched, spy.watched)
		}
	}
}

// TestConcurrentDeletesLeaveNothingTracked forces the overlap where deleting A
// is about to hand tracking to B while B is being deleted too.
func TestConcurrentDeletesLeaveNothingTracked(t *testing.T) {
	srv, _, spy, _, _ := serverWithAdmin(t)
	ctx := context.Background()
	a, _ := srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: "app", Enabled: true, OnDemandEnabled: true, OnDemandURL: "http://a"})
	b, _ := srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: "app", Enabled: true, OnDemandEnabled: true, OnDemandURL: "http://b"})

	bDeleted := make(chan error, 1)
	finished := make(chan struct{})
	spy.beforeWatch = func() {
		go func() {
			bDeleted <- srv.deleteScheduleByID(ctx, b.ID)
			close(finished)
		}()
		// Give B's delete every chance to finish first; it must wait for us.
		select {
		case <-finished:
		case <-time.After(300 * time.Millisecond):
		}
	}
	if err := srv.deleteScheduleByID(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-bDeleted; err != nil {
		t.Fatal(err)
	}
	if spy.tracking != "" {
		t.Errorf("still tracking deleted schedule %s", spy.tracking)
	}
}
