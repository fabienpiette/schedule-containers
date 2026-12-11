package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/fabienpiette/schedule-containers/internal/models"
	"github.com/go-chi/chi/v5"
)

// TestDeletesDoNotSwapThePage: htmx.ajax without a target swaps the answer into
// <body>, and a delete answers with an empty 200, which blanked the page. Delete
// buttons must go through deleteItem, which turns swapping off.
func TestDeletesDoNotSwapThePage(t *testing.T) {
	calls := regexp.MustCompile(`htmx\.ajax\(\s*['"]DELETE['"][^)]*\)`)
	safe := regexp.MustCompile(`swap:\s*'none'`)
	files, err := fs.Glob(embeddedFS, "templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates found: %v", err)
	}
	found := 0
	for _, name := range files {
		html, err := fs.ReadFile(embeddedFS, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, call := range calls.FindAllString(string(html), -1) {
			found++
			if !safe.MatchString(call) {
				t.Errorf("%s: %s would replace the whole page; use deleteItem", name, call)
			}
		}
	}
	if found == 0 {
		t.Error("found no delete call: has deleteItem moved or changed?")
	}
}

func TestDeleteStackConfirmsToHtmx(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	stack, err := srv.store.CreateStack(t.Context(), &models.Stack{Name: "media", StopCron: "0 18 * * *"})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Delete("/api/stacks/{id}", srv.apiDeleteStack)
	req := httptest.NewRequest(http.MethodDelete, "/api/stacks/"+stack.ID, nil)
	req.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("X-Toast-Message") == "" {
		t.Errorf("got %d, toast %q; want 200 and a message", w.Code, w.Header().Get("X-Toast-Message"))
	}
}
