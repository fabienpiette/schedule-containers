package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/fabienpiette/schedule-containers/internal/config"
	"github.com/fabienpiette/schedule-containers/internal/cronpresets"
	"github.com/fabienpiette/schedule-containers/internal/docker"
	"github.com/fabienpiette/schedule-containers/internal/models"
	"github.com/fabienpiette/schedule-containers/internal/ondemand"
	"github.com/fabienpiette/schedule-containers/internal/store"
)

func setupTestServer(t *testing.T) (*Server, *mockSchedulerService) {
	t.Helper()
	srv, mock, _ := newTestServer(t, nil)
	return srv, mock
}

// setupTestServerWithOnDemand is setupTestServer with a recording spy wired
// in as both the container and stack on-demand services.
func setupTestServerWithOnDemand(t *testing.T) (*Server, *mockSchedulerService, *spyOnDemand) {
	t.Helper()
	return newTestServer(t, &spyOnDemand{})
}

func newTestServer(t *testing.T, spy *spyOnDemand) (*Server, *mockSchedulerService, *spyOnDemand) {
	t.Helper()
	f, err := os.CreateTemp("", "test-*.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(f.Name()) })
	f.Close()

	db, err := store.Open(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	presetPath := os.TempDir() + "/test-presets-" + t.Name() + ".yaml"
	presetSvc, err := cronpresets.NewService(presetPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(presetPath) })

	mockSched := &mockSchedulerService{schedules: make(map[string]*models.Schedule)}
	cfg := &config.Config{WebHost: "127.0.0.1", WebPort: 0}

	dockerClient, _ := docker.NewClient("unix:///var/run/docker.sock")
	var odm OnDemandService
	var sodm StackOnDemandService
	if spy != nil {
		odm, sodm = spy, spy
	}
	srv := NewServer(cfg, db, dockerClient, mockSched, presetSvc, odm, sodm, &spyLogWatch{})
	return srv, mockSched, spy
}

// spyLogWatch is a thread-safe LogWatchService test double that records
// which rule IDs each method was called with, so tests can assert the
// manager live-update invariant (create->AddRule, update->UpdateRule only,
// toggle->AddRule/RemoveRule, delete->RemoveRule) instead of just trusting it.
type spyLogWatch struct {
	mu      sync.Mutex
	added   []string // rule IDs passed to AddRule
	updated []string // rule IDs passed to UpdateRule
	removed []string // rule IDs passed to RemoveRule
}

func (s *spyLogWatch) AddRule(r models.LogRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.added = append(s.added, r.ID)
}

func (s *spyLogWatch) UpdateRule(r models.LogRule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updated = append(s.updated, r.ID)
}

func (s *spyLogWatch) RemoveRule(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, id)
}

type mockSchedulerService struct {
	schedules map[string]*models.Schedule
	added     []*models.Schedule
	removed   []string
	// stacksAdded/stacksRemoved record stack IDs passed to AddStack/RemoveStack.
	stacksAdded   []string
	stacksRemoved []string
}

// spyOnDemand is a test double for both OnDemandService and
// StackOnDemandService that records which containers/stacks were
// unwatched, added or removed.
type spyOnDemand struct {
	beforeWatch   func()   // runs inside Watch, before it takes effect
	tracking      string   // schedule ID tracked after the last Watch or Unwatch
	watched       []string // schedule IDs
	unwatched     []string
	stacksAdded   []string
	stacksRemoved []string
}

func (s *spyOnDemand) WakeContainer(ctx context.Context, containerName string) (*ondemand.WakeResult, error) {
	return nil, nil
}
func (s *spyOnDemand) CheckHealth(ctx context.Context, containerName string) (*ondemand.HealthResult, error) {
	return nil, nil
}
func (s *spyOnDemand) Watch(schedule *models.Schedule) {
	if s.beforeWatch != nil {
		s.beforeWatch()
	}
	s.watched = append(s.watched, schedule.ID)
	s.tracking = schedule.ID
}
func (s *spyOnDemand) Unwatch(containerName string) {
	s.unwatched = append(s.unwatched, containerName)
	s.tracking = ""
}
func (s *spyOnDemand) AddStack(stack *models.Stack) { s.stacksAdded = append(s.stacksAdded, stack.ID) }
func (s *spyOnDemand) RemoveStack(stackID string)   { s.stacksRemoved = append(s.stacksRemoved, stackID) }
func (s *spyOnDemand) WakeStack(ctx context.Context, stackName string) (*ondemand.WakeResult, error) {
	return nil, nil
}
func (s *spyOnDemand) CheckStackHealth(ctx context.Context, stackName string) (*ondemand.HealthResult, error) {
	return nil, nil
}

func (m *mockSchedulerService) AddSchedule(schedule *models.Schedule) error {
	m.added = append(m.added, schedule)
	m.schedules[schedule.ID] = schedule
	return nil
}

func (m *mockSchedulerService) RemoveSchedule(scheduleID string) error {
	m.removed = append(m.removed, scheduleID)
	delete(m.schedules, scheduleID)
	return nil
}

func (m *mockSchedulerService) ScheduleCount() int {
	return len(m.schedules)
}

func (m *mockSchedulerService) AddStack(stack *models.Stack) error {
	m.stacksAdded = append(m.stacksAdded, stack.ID)
	return nil
}

func (m *mockSchedulerService) RemoveStack(stackID string) {
	m.stacksRemoved = append(m.stacksRemoved, stackID)
}

func (m *mockSchedulerService) UpdateStack(stack *models.Stack) error {
	return nil
}

func TestAPIListSchedules(t *testing.T) {
	srv, _ := setupTestServer(t)

	sched := &models.Schedule{
		ContainerName: "my-app",
		DisplayName:   "My App",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
	}
	srv.store.CreateSchedule(context.Background(), sched)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/schedules", nil)
	srv.apiListSchedules(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var schedules []models.Schedule
	if err := json.NewDecoder(w.Body).Decode(&schedules); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if len(schedules) != 1 {
		t.Errorf("expected 1 schedule, got %d", len(schedules))
	}
}

func TestAPICreateSchedule(t *testing.T) {
	srv, mockSched := setupTestServer(t)

	body := `{"container_name":"my-app","display_name":"My App","start_cron":"0 8 * * *","stop_cron":"0 18 * * *","enabled":true}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/schedules", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateSchedule(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d, body: %s", w.Code, w.Body.String())
	}
	if len(mockSched.added) != 1 {
		t.Errorf("expected 1 schedule added to scheduler, got %d", len(mockSched.added))
	}
}

func TestAPICreateScheduleInvalidCron(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"container_name":"my-app","start_cron":"invalid","stop_cron":"0 18 * * *","enabled":true}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/schedules", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateSchedule(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPIDeleteSchedule(t *testing.T) {
	srv, mockSched := setupTestServer(t)

	sched := &models.Schedule{
		ContainerName: "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
	}
	created, _ := srv.store.CreateSchedule(context.Background(), sched)

	r := chi.NewRouter()
	r.Delete("/api/schedules/{id}", srv.apiDeleteSchedule)

	req := httptest.NewRequest(http.MethodDelete, "/api/schedules/"+created.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", w.Code)
	}
	if len(mockSched.removed) != 1 {
		t.Errorf("expected 1 schedule removed from scheduler, got %d", len(mockSched.removed))
	}
}

func TestAPIToggleSchedule(t *testing.T) {
	srv, _ := setupTestServer(t)

	sched := &models.Schedule{
		ContainerName: "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
	}
	created, _ := srv.store.CreateSchedule(context.Background(), sched)

	r := chi.NewRouter()
	r.Post("/api/schedules/{id}/toggle", srv.apiToggleSchedule)

	req := httptest.NewRequest(http.MethodPost, "/api/schedules/"+created.ID+"/toggle", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var result models.Schedule
	json.NewDecoder(w.Body).Decode(&result)
	if result.Enabled != false {
		t.Errorf("expected Enabled=false after toggle, got %v", result.Enabled)
	}
}

func TestAPIUpdateSchedule(t *testing.T) {
	srv, mockSched := setupTestServer(t)

	sched := &models.Schedule{
		ContainerName: "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
	}
	created, _ := srv.store.CreateSchedule(context.Background(), sched)

	body := `{"container_name":"my-app","start_cron":"0 9 * * *","stop_cron":"0 19 * * *","enabled":true}`
	r := chi.NewRouter()
	r.Put("/api/schedules/{id}", srv.apiUpdateSchedule)

	req := httptest.NewRequest(http.MethodPut, "/api/schedules/"+created.ID, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var updated models.Schedule
	json.NewDecoder(w.Body).Decode(&updated)
	if updated.StartCron != "0 9 * * *" {
		t.Errorf("expected start_cron updated, got %s", updated.StartCron)
	}

	schedAdded := mockSched.added[len(mockSched.added)-1]
	if schedAdded.StartCron != "0 9 * * *" {
		t.Errorf("expected scheduler to have updated schedule, got %s", schedAdded.StartCron)
	}
}

func TestAPICreateScheduleMissingContainer(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"start_cron":"0 8 * * *","stop_cron":"0 18 * * *","enabled":true}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/schedules", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateSchedule(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPICreateScheduleMissingCron(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"container_name":"my-app","enabled":true}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/schedules", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateSchedule(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPICreateScheduleDisabledNotAddedToRunner(t *testing.T) {
	srv, mockSched := setupTestServer(t)

	body := `{"container_name":"my-app","start_cron":"0 8 * * *","stop_cron":"0 18 * * *","enabled":false}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/schedules", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateSchedule(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", w.Code)
	}
	if len(mockSched.added) != 0 {
		t.Errorf("expected 0 schedules added to runner for disabled schedule, got %d", len(mockSched.added))
	}
}

func TestAPIListPresets(t *testing.T) {
	srv, _ := setupTestServer(t)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/presets", nil)
	srv.apiListPresets(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var presets []models.CronPreset
	if err := json.NewDecoder(w.Body).Decode(&presets); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if len(presets) == 0 {
		t.Error("expected non-empty presets list")
	}
}

func TestAPICreateCustomPreset(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"label":"Late Start","expression":"0 10 * * 1-5","category":"Custom","description":"Weekdays at 10am"}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/presets", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateCustomPreset(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d, body: %s", w.Code, w.Body.String())
	}

	var preset models.CronPreset
	json.NewDecoder(w.Body).Decode(&preset)
	if preset.Label != "Late Start" {
		t.Errorf("expected label 'Late Start', got %s", preset.Label)
	}
	if preset.Expression != "0 10 * * 1-5" {
		t.Errorf("expected expression, got %s", preset.Expression)
	}
	if preset.ID == "" {
		t.Error("expected non-empty ID")
	}
}

func TestAPICreateCustomPresetInvalidCron(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"label":"Bad","expression":"invalid","category":"Custom"}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/presets", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateCustomPreset(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPICreateCustomPresetMissingLabel(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"expression":"0 8 * * *"}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/presets", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateCustomPreset(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPIDeleteCustomPreset(t *testing.T) {
	srv, _ := setupTestServer(t)

	created, err := srv.presetService.Create("ToDelete", "0 8 * * *", "Custom", "")
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	r.Delete("/api/presets/{id}", srv.apiDeleteCustomPreset)

	req := httptest.NewRequest(http.MethodDelete, "/api/presets/"+created.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", w.Code)
	}

	presets := srv.presetService.List()
	for _, p := range presets {
		if p.ID == created.ID {
			t.Error("preset should have been deleted")
		}
	}
}

func TestAPIExportSchedules(t *testing.T) {
	srv, _ := setupTestServer(t)

	srv.store.CreateSchedule(context.Background(), &models.Schedule{
		ContainerName: "my-app",
		DisplayName:   "My App",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/export", nil)
	srv.apiExportSchedules(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	ct := w.Header().Get("Content-Type")
	if ct != "application/yaml" {
		t.Errorf("expected application/yaml, got %s", ct)
	}
	if len(w.Body.Bytes()) == 0 {
		t.Error("expected non-empty body")
	}
}

func TestAPIImportSchedules(t *testing.T) {
	srv, mockSched := setupTestServer(t)

	yaml := `schedules:
  - container: my-app
    start_cron: "0 8 * * *"
    stop_cron: "0 18 * * *"
    enabled: true
  - container: redis
    start_cron: "0 9 * * *"
    stop_cron: "0 21 * * *"
    enabled: true
`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/import", bytes.NewBufferString(yaml))
	req.Header.Set("Content-Type", "application/yaml")
	srv.apiImportSchedules(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var result map[string]int
	json.NewDecoder(w.Body).Decode(&result)
	if result["imported"] != 2 {
		t.Errorf("expected 2 imported, got %d", result["imported"])
	}
	if result["total"] != 2 {
		t.Errorf("expected 2 total, got %d", result["total"])
	}
	if len(mockSched.added) != 2 {
		t.Errorf("expected 2 schedules added to runner, got %d", len(mockSched.added))
	}
}

func TestAPIImportSchedulesMultipart(t *testing.T) {
	srv, _ := setupTestServer(t)

	yaml := `schedules:
  - container: webapp
    start_cron: "0 7 * * 1-5"
    stop_cron: "0 19 * * 1-5"
    enabled: true
`
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, _ := writer.CreateFormFile("file", "schedules.yaml")
	part.Write([]byte(yaml))
	writer.Close()

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/import", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	srv.apiImportSchedules(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var result map[string]int
	json.NewDecoder(w.Body).Decode(&result)
	if result["imported"] != 1 {
		t.Errorf("expected 1 imported, got %d", result["imported"])
	}
}

func TestAPIImportSchedulesInvalidYAML(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `not valid yaml: {{{`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/import", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/yaml")
	srv.apiImportSchedules(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPIImportSchedulesInvalidCron(t *testing.T) {
	srv, _ := setupTestServer(t)

	yaml := `schedules:
  - container: my-app
    start_cron: "invalid"
    stop_cron: "0 18 * * *"
    enabled: true
`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/import", bytes.NewBufferString(yaml))
	req.Header.Set("Content-Type", "application/yaml")
	srv.apiImportSchedules(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}
func TestAPIListTags(t *testing.T) {
	srv, _ := setupTestServer(t)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tags", nil)
	srv.apiListTags(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var tags []models.Tag
	if err := json.NewDecoder(w.Body).Decode(&tags); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
}

func TestAPICreateTag(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"name":"business-hours","start_cron":"0 8 * * 1-5","stop_cron":"0 18 * * 1-5","enabled":true}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tags", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateTag(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d, body: %s", w.Code, w.Body.String())
	}

	var tag models.Tag
	json.NewDecoder(w.Body).Decode(&tag)
	if tag.Name != "business-hours" {
		t.Errorf("expected name 'business-hours', got %s", tag.Name)
	}
	if tag.ID == "" {
		t.Error("expected non-empty ID")
	}
}

func TestAPICreateTagInvalidCron(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"name":"bad","start_cron":"invalid","stop_cron":"0 18 * * *"}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tags", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateTag(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPICreateTagDuplicateName(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"name":"test-tag","start_cron":"0 8 * * *","stop_cron":"0 18 * * *"}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tags", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.apiCreateTag(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", w.Code)
	}

	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/tags", bytes.NewBufferString(body))
	req2.Header.Set("Content-Type", "application/json")
	srv.apiCreateTag(w2, req2)

	if w2.Code != http.StatusConflict {
		t.Errorf("expected 409 for duplicate name, got %d", w2.Code)
	}
}

func TestAPIGetTag(t *testing.T) {
	srv, _ := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})

	r := chi.NewRouter()
	r.Get("/api/tags/{id}", srv.apiGetTag)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tags/"+tag.ID, nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestAPIUpdateTag(t *testing.T) {
	srv, _ := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})

	body := `{"name":"test","start_cron":"0 9 * * *","stop_cron":"0 18 * * *","enabled":true}`
	r := chi.NewRouter()
	r.Put("/api/tags/{id}", srv.apiUpdateTag)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/tags/"+tag.ID, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var updated models.Tag
	json.NewDecoder(w.Body).Decode(&updated)
	if updated.StartCron != "0 9 * * *" {
		t.Errorf("expected start_cron updated, got %s", updated.StartCron)
	}
}

func TestAPIDeleteTag(t *testing.T) {
	srv, mockSched := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})
	tagID := tag.ID
	sched, _ := srv.store.CreateSchedule(context.Background(), &models.Schedule{
		ContainerName: "my-app",
		DisplayName:   "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
		TagID:         &tagID,
	})
	mockSched.added = nil

	r := chi.NewRouter()
	r.Delete("/api/tags/{id}", srv.apiDeleteTag)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/tags/"+tag.ID, nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", w.Code)
	}

	schedules, _ := srv.store.ListSchedules(context.Background())
	for _, s := range schedules {
		if s.ID == sched.ID {
			t.Error("tag-derived schedule should have been deleted")
		}
	}
	if len(mockSched.removed) != 1 || mockSched.removed[0] != sched.ID {
		t.Errorf("expected scheduler.RemoveSchedule called for %s", sched.ID)
	}
}

func TestAPIToggleTag(t *testing.T) {
	srv, _ := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})
	tagID := tag.ID
	srv.store.CreateSchedule(context.Background(), &models.Schedule{
		ContainerName: "my-app",
		DisplayName:   "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
		TagID:         &tagID,
	})

	r := chi.NewRouter()
	r.Post("/api/tags/{id}/toggle", srv.apiToggleTag)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tags/"+tag.ID+"/toggle", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}

	var toggled models.Tag
	json.NewDecoder(w.Body).Decode(&toggled)
	if toggled.Enabled != false {
		t.Errorf("expected tag Enabled=false after toggle, got %v", toggled.Enabled)
	}

	schedules, _ := srv.store.ListSchedulesByTag(context.Background(), tag.ID)
	for _, s := range schedules {
		if s.Enabled != false {
			t.Errorf("expected schedule Enabled=false after tag toggle, got %v", s.Enabled)
		}
	}
}

func TestAPIApplyTagToContainers(t *testing.T) {
	srv, _ := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})

	r := chi.NewRouter()
	r.Post("/api/tags/{id}/containers", srv.apiApplyTagToContainers)

	body := `{"containers":["my-app","redis"]}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/tags/"+tag.ID+"/containers", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}

	schedules, _ := srv.store.ListSchedulesByTag(context.Background(), tag.ID)
	if len(schedules) != 2 {
		t.Errorf("expected 2 schedules for tag, got %d", len(schedules))
	}
}

// TestAPIApplySecondTagToContainer: a container can carry several tags (issue
// #2). Applying a second tag adds its own schedule and registers it with the
// scheduler, leaving the first tag's schedule in place.
func TestAPIApplySecondTagToContainer(t *testing.T) {
	srv, mockSched := setupTestServer(t)
	ctx := context.Background()
	weekday, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "weekday", StartCron: "0 19 * * 1-5", StopCron: "0 22 * * 1-5", Enabled: true})
	weekend, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "weekend", StartCron: "0 8 * * 0,6", StopCron: "0 23 * * 0,6", Enabled: true})

	r := chi.NewRouter()
	r.Post("/api/tags/{id}/containers", srv.apiApplyTagToContainers)
	for _, tag := range []*models.Tag{weekday, weekend} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/tags/"+tag.ID+"/containers", bytes.NewBufferString(`{"containers":["my-app"]}`))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("apply %s: expected 200, got %d, body: %s", tag.Name, w.Code, w.Body.String())
		}
	}

	for _, tag := range []*models.Tag{weekday, weekend} {
		sched, err := srv.store.GetScheduleByTagAndContainer(ctx, tag.ID, "my-app")
		if err != nil || sched == nil {
			t.Fatalf("no %s schedule for my-app: %v", tag.Name, err)
		}
		if sched.StartCron != tag.StartCron || sched.StopCron != tag.StopCron {
			t.Errorf("%s schedule crons = %q/%q, want %q/%q", tag.Name, sched.StartCron, sched.StopCron, tag.StartCron, tag.StopCron)
		}
	}
	if len(mockSched.added) != 2 {
		t.Errorf("expected 2 schedules registered with the scheduler, got %d", len(mockSched.added))
	}
}

func TestAPIRemoveTagFromContainer(t *testing.T) {
	srv, _ := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})
	tagID := tag.ID
	srv.store.CreateSchedule(context.Background(), &models.Schedule{
		ContainerName: "my-app",
		DisplayName:   "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
		TagID:         &tagID,
	})

	r := chi.NewRouter()
	r.Delete("/api/tags/{id}/containers/{name}", srv.apiRemoveTagFromContainer)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/tags/"+tag.ID+"/containers/my-app", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Errorf("expected 204, got %d", w.Code)
	}

	schedules, _ := srv.store.ListSchedulesByTag(context.Background(), tag.ID)
	if len(schedules) != 0 {
		t.Errorf("expected 0 schedules for tag after removal, got %d", len(schedules))
	}
}

func TestAPIUpdateScheduleRejectsCronChangeForTagSchedule(t *testing.T) {
	srv, _ := setupTestServer(t)

	tag, _ := srv.store.CreateTag(context.Background(), &models.Tag{Name: "test", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})
	tagID := tag.ID
	created, _ := srv.store.CreateSchedule(context.Background(), &models.Schedule{
		ContainerName: "my-app",
		DisplayName:   "my-app",
		StartCron:     "0 8 * * *",
		StopCron:      "0 18 * * *",
		Enabled:       true,
		TagID:         &tagID,
	})

	body := `{"container_name":"my-app","start_cron":"0 9 * * *","stop_cron":"0 18 * * *","enabled":true}`
	r := chi.NewRouter()
	r.Put("/api/schedules/{id}", srv.apiUpdateSchedule)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/schedules/"+created.ID, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestAPICreateLogRule_ValidatesRegex(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"container_name":"web","pattern":"([","match_type":"regex","enabled":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/log-rules", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.apiCreateLogRule(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid regex, got %d", w.Code)
	}
}

func TestAPICreateLogRule_Succeeds(t *testing.T) {
	srv, _ := setupTestServer(t)

	body := `{"container_name":"web","pattern":"boom","match_type":"substring","enabled":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/log-rules", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.apiCreateLogRule(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d (%s)", w.Code, w.Body.String())
	}
	rules, _ := srv.store.ListLogRules(context.Background())
	if len(rules) != 1 || rules[0].ContainerName != "web" {
		t.Fatalf("expected 1 rule for web, got %+v", rules)
	}

	spy := srv.logwatch.(*spyLogWatch)
	if len(spy.added) != 1 || spy.added[0] != rules[0].ID {
		t.Fatalf("expected AddRule called once with %s, got %+v", rules[0].ID, spy.added)
	}
	if len(spy.updated) != 0 {
		t.Fatalf("expected UpdateRule not called, got %+v", spy.updated)
	}
	if len(spy.removed) != 0 {
		t.Fatalf("expected RemoveRule not called, got %+v", spy.removed)
	}
}

func TestAPIListLogRules_HTMLPartial(t *testing.T) {
	srv, _ := setupTestServer(t)
	if _, err := srv.store.CreateLogRule(context.Background(), &models.LogRule{
		ContainerName: "web", Pattern: "boom", MatchType: models.MatchSubstring, Enabled: true,
	}); err != nil {
		t.Fatalf("seed rule: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/log-rules", nil)
	req.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	srv.apiListLogRules(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("expected text/html content-type, got %q", ct)
	}
	body := strings.TrimSpace(w.Body.String())
	if !strings.Contains(body, "web") || !strings.Contains(body, "boom") {
		t.Fatalf("expected tbody partial with rule content, got: %s", body)
	}
	if strings.HasPrefix(body, "[") || strings.HasPrefix(body, "{") {
		t.Fatalf("expected HTML partial, got JSON: %s", body)
	}
}

func TestAPIUpdateLogRule_CallsUpdateRuleNotAddRule(t *testing.T) {
	srv, _ := setupTestServer(t)

	created, err := srv.store.CreateLogRule(context.Background(), &models.LogRule{
		ContainerName: "web",
		Pattern:       "boom",
		MatchType:     models.MatchSubstring,
		Enabled:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	spy := srv.logwatch.(*spyLogWatch)
	spy.added = nil // discard any calls made outside this test's scope (none expected, but keep it isolated)

	body := `{"container_name":"web","pattern":"crash","match_type":"substring","enabled":true}`
	r := chi.NewRouter()
	r.Put("/api/log-rules/{id}", srv.apiUpdateLogRule)

	req := httptest.NewRequest(http.MethodPut, "/api/log-rules/"+created.ID, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	if len(spy.updated) != 1 || spy.updated[0] != created.ID {
		t.Fatalf("expected UpdateRule called once with %s, got %+v", created.ID, spy.updated)
	}
	if len(spy.added) != 0 {
		t.Fatalf("edit must never go through AddRule, got %+v", spy.added)
	}
}

func TestAPIToggleLogRule_CallsAddOrRemove(t *testing.T) {
	srv, _ := setupTestServer(t)

	created, err := srv.store.CreateLogRule(context.Background(), &models.LogRule{
		ContainerName: "web",
		Pattern:       "boom",
		MatchType:     models.MatchSubstring,
		Enabled:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	spy := srv.logwatch.(*spyLogWatch)
	spy.added = nil // ignore the AddRule call from creation above

	r := chi.NewRouter()
	r.Post("/api/log-rules/{id}/toggle", srv.apiToggleLogRule)

	// First toggle: enabled -> disabled.
	req := httptest.NewRequest(http.MethodPost, "/api/log-rules/"+created.ID+"/toggle", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	if len(spy.removed) != 1 || spy.removed[0] != created.ID {
		t.Fatalf("expected RemoveRule called once with %s after disabling, got %+v", created.ID, spy.removed)
	}
	if len(spy.added) != 0 {
		t.Fatalf("expected AddRule not called when disabling, got %+v", spy.added)
	}

	// Second toggle: disabled -> enabled.
	req = httptest.NewRequest(http.MethodPost, "/api/log-rules/"+created.ID+"/toggle", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	if len(spy.added) != 1 || spy.added[0] != created.ID {
		t.Fatalf("expected AddRule called once with %s after re-enabling, got %+v", created.ID, spy.added)
	}
}

func TestAPIDeleteLogRule_CallsRemoveRule(t *testing.T) {
	srv, _ := setupTestServer(t)

	created, err := srv.store.CreateLogRule(context.Background(), &models.LogRule{
		ContainerName: "web",
		Pattern:       "boom",
		MatchType:     models.MatchSubstring,
		Enabled:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	spy := srv.logwatch.(*spyLogWatch)
	spy.added = nil // ignore the AddRule call from creation above

	r := chi.NewRouter()
	r.Delete("/api/log-rules/{id}", srv.apiDeleteLogRule)

	req := httptest.NewRequest(http.MethodDelete, "/api/log-rules/"+created.ID, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d (%s)", w.Code, w.Body.String())
	}
	if len(spy.removed) != 1 || spy.removed[0] != created.ID {
		t.Fatalf("expected RemoveRule called once with %s, got %+v", created.ID, spy.removed)
	}
}

// The Stacks tab's per-row Enable/Disable button posts with HTMX and swaps
// the row's outerHTML, so an HTMX toggle must answer with the stack-row
// partial, not JSON.
func TestAPIToggleStack_HTMLReturnsRow(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	created, _ := srv.store.CreateStack(context.Background(), &models.Stack{
		Name: "media", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true,
	})

	r := chi.NewRouter()
	r.Post("/api/stacks/{id}/toggle", srv.apiToggleStack)
	req := httptest.NewRequest(http.MethodPost, "/api/stacks/"+created.ID+"/toggle", nil)
	req.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	body := w.Body.String()
	for _, want := range []string{`id="stack-` + created.ID + `"`, "status-off", `class="row-select"`} {
		if !strings.Contains(body, want) {
			t.Errorf("row HTML missing %q; body: %s", want, body)
		}
	}
	if w.Header().Get("X-Toast-Message") == "" {
		t.Error("missing X-Toast-Message header")
	}
}

func TestAPIToggleStack_JSONUnchanged(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	created, _ := srv.store.CreateStack(context.Background(), &models.Stack{
		Name: "media", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true,
	})

	r := chi.NewRouter()
	r.Post("/api/stacks/{id}/toggle", srv.apiToggleStack)
	req := httptest.NewRequest(http.MethodPost, "/api/stacks/"+created.ID+"/toggle", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var got models.Stack
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if got.ID != created.ID || got.Enabled {
		t.Errorf("got %+v, want id %s disabled", got, created.ID)
	}
}

// tagRequest sends a JSON request to the tag and schedule routes.
func tagRequest(srv *Server, method, path, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Post("/api/tags", srv.apiCreateTag)
	r.Put("/api/tags/{id}", srv.apiUpdateTag)
	r.Post("/api/tags/{id}/containers", srv.apiApplyTagToContainers)
	r.Put("/api/schedules/{id}", srv.apiUpdateSchedule)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

// TestAPICreateTagOneSided: a tag needs a start or a stop cron, not both (#8).
func TestAPICreateTagOneSided(t *testing.T) {
	srv, _ := setupTestServer(t)
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"stop only", `{"name":"t","stop_cron":"0 19 * * *","enabled":true}`, http.StatusCreated},
		{"start only", `{"name":"t2","start_cron":"0 8 * * *","stop_cron":"","enabled":true}`, http.StatusCreated},
		{"neither", `{"name":"t","enabled":true}`, http.StatusBadRequest},
		{"invalid stop, no start", `{"name":"t","stop_cron":"nope","enabled":true}`, http.StatusBadRequest},
		{"invalid start, no stop", `{"name":"t","start_cron":"nope","enabled":true}`, http.StatusBadRequest},
	} {
		if w := tagRequest(srv, http.MethodPost, "/api/tags", tc.body); w.Code != tc.want {
			t.Errorf("%s: got %d, want %d: %s", tc.name, w.Code, tc.want, w.Body.String())
		}
	}
}

// TestAPIUpdateTagOneSided walks a tag applied to a container from both crons
// to stop-only and back. An explicit "" clears a cron; leaving the field out
// keeps it. The container's schedule and cron jobs must follow each time.
func TestAPIUpdateTagOneSided(t *testing.T) {
	srv, mock := setupTestServer(t)
	ctx := context.Background()
	tag, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "t", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true})
	path := "/api/tags/" + tag.ID
	if w := tagRequest(srv, http.MethodPost, path+"/containers", `{"containers":["app"]}`); w.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}

	for _, tc := range []struct{ name, body, start, stop string }{
		{"to stop-only", `{"name":"t","start_cron":"","stop_cron":"0 19 * * *","enabled":true}`, "", "0 19 * * *"},
		{"omitted crons kept", `{"name":"t","enabled":true}`, "", "0 19 * * *"},
		{"back to both", `{"name":"t","start_cron":"0 7 * * *","enabled":true}`, "0 7 * * *", "0 19 * * *"},
		{"to start-only", `{"name":"t","stop_cron":"","enabled":true}`, "0 7 * * *", ""},
	} {
		if w := tagRequest(srv, http.MethodPut, path, tc.body); w.Code != http.StatusOK {
			t.Fatalf("%s: got %d: %s", tc.name, w.Code, w.Body.String())
		}
		got, _ := srv.store.GetTag(ctx, tag.ID)
		if got.StartCron != tc.start || got.StopCron != tc.stop {
			t.Errorf("%s: tag crons = %q/%q, want %q/%q", tc.name, got.StartCron, got.StopCron, tc.start, tc.stop)
		}
		sched, _ := srv.store.GetScheduleByTagAndContainer(ctx, tag.ID, "app")
		if sched.StartCron != tc.start || sched.StopCron != tc.stop {
			t.Errorf("%s: schedule crons = %q/%q, want %q/%q", tc.name, sched.StartCron, sched.StopCron, tc.start, tc.stop)
		}
		reg := mock.schedules[sched.ID]
		if reg == nil || reg.StartCron != tc.start || reg.StopCron != tc.stop {
			t.Errorf("%s: registered schedule = %+v, want crons %q/%q", tc.name, reg, tc.start, tc.stop)
		}
	}

	for name, body := range map[string]string{
		"neither cron": `{"name":"t","start_cron":"","stop_cron":"","enabled":true}`,
		"blank name":   `{"name":"  ","stop_cron":"0 19 * * *","enabled":true}`,
	} {
		if w := tagRequest(srv, http.MethodPut, path, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", name, w.Code)
		}
	}
}

// TestAPIUpdateScheduleFromOneSidedTag: a schedule created by a stop-only tag
// can be edited; a manual schedule still needs both crons.
func TestAPIUpdateScheduleFromOneSidedTag(t *testing.T) {
	srv, _ := setupTestServer(t)
	ctx := context.Background()
	tag, _ := srv.store.CreateTag(ctx, &models.Tag{Name: "t", StopCron: "0 19 * * *", Enabled: true})
	tagged, _ := srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: "app", StopCron: "0 19 * * *", Enabled: true, TagID: &tag.ID})
	manual, _ := srv.store.CreateSchedule(ctx, &models.Schedule{ContainerName: "db", StartCron: "0 8 * * *", StopCron: "0 19 * * *", Enabled: true})

	w := tagRequest(srv, http.MethodPut, "/api/schedules/"+tagged.ID, `{"container_name":"app","display_name":"My App","start_cron":"","stop_cron":"0 19 * * *","enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tagged: got %d: %s", w.Code, w.Body.String())
	}
	got, _ := srv.store.GetSchedule(ctx, tagged.ID)
	if got.DisplayName != "My App" || got.Enabled || got.TagID == nil {
		t.Errorf("tagged schedule not updated as asked: %+v", got)
	}
	if w := tagRequest(srv, http.MethodPut, "/api/schedules/"+manual.ID, `{"container_name":"db","start_cron":"","stop_cron":"0 19 * * *","enabled":true}`); w.Code != http.StatusBadRequest {
		t.Errorf("manual: got %d, want 400", w.Code)
	}
}
