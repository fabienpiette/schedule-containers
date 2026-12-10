package yamlconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

func TestFromSchedules(t *testing.T) {
	schedules := []models.Schedule{
		{
			ContainerName: "my-app",
			DisplayName:   "My App",
			StartCron:     "0 8 * * 1-5",
			StopCron:      "0 18 * * 1-5",
			Enabled:       true,
		},
		{
			ContainerName: "redis",
			DisplayName:   "Redis",
			StartCron:     "0 9 * * *",
			StopCron:      "0 21 * * *",
			Enabled:       false,
		},
	}

	data := FromSchedules(schedules)
	if len(data) == 0 {
		t.Fatal("expected non-empty YAML output")
	}

	parsed, err := ToSchedules(data)
	if err != nil {
		t.Fatalf("failed to parse exported YAML: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("expected 2 schedules, got %d", len(parsed))
	}
	if parsed[0].ContainerName != "my-app" {
		t.Errorf("expected my-app, got %s", parsed[0].ContainerName)
	}
	if parsed[0].StartCron != "0 8 * * 1-5" {
		t.Errorf("expected start cron, got %s", parsed[0].StartCron)
	}
	if parsed[1].Enabled != false {
		t.Errorf("expected enabled=false, got %v", parsed[1].Enabled)
	}
}

func TestToSchedulesValidation(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr bool
	}{
		{
			name: "valid",
			yaml: `schedules:
  - container: my-app
    start_cron: "0 8 * * *"
    stop_cron: "0 18 * * *"
    enabled: true`,
			wantErr: false,
		},
		{
			name: "missing container",
			yaml: `schedules:
  - start_cron: "0 8 * * *"
    stop_cron: "0 18 * * *"
    enabled: true`,
			wantErr: true,
		},
		{
			name: "missing start_cron",
			yaml: `schedules:
  - container: my-app
    stop_cron: "0 18 * * *"
    enabled: true`,
			wantErr: true,
		},
		{
			name: "invalid cron",
			yaml: `schedules:
  - container: my-app
    start_cron: "invalid"
    stop_cron: "0 18 * * *"
    enabled: true`,
			wantErr: true,
		},
		{
			name: "display_name defaults to container",
			yaml: `schedules:
  - container: my-app
    start_cron: "0 8 * * *"
    stop_cron: "0 18 * * *"
    enabled: true`,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ToSchedules([]byte(tt.yaml))
			if tt.wantErr && err == nil {
				t.Error("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

func TestRoundTrip(t *testing.T) {
	original := []models.Schedule{
		{
			ContainerName: "webapp",
			DisplayName:   "Web App",
			StackName:     "webstack",
			StartCron:     "0 7 * * 1-5",
			StopCron:      "0 19 * * 1-5",
			Enabled:       true,
		},
	}

	data := FromSchedules(original)
	parsed, err := ToSchedules(data)
	if err != nil {
		t.Fatalf("failed to parse: %v", err)
	}

	if parsed[0].ContainerName != original[0].ContainerName {
		t.Errorf("container name mismatch: got %s, want %s", parsed[0].ContainerName, original[0].ContainerName)
	}
	if parsed[0].StartCron != original[0].StartCron {
		t.Errorf("start cron mismatch: got %s, want %s", parsed[0].StartCron, original[0].StartCron)
	}
	if parsed[0].StopCron != original[0].StopCron {
		t.Errorf("stop cron mismatch: got %s, want %s", parsed[0].StopCron, original[0].StopCron)
	}
	if parsed[0].DisplayName != original[0].DisplayName {
		t.Errorf("display name mismatch: got %s, want %s", parsed[0].DisplayName, original[0].DisplayName)
	}
}

func TestExportToFile(t *testing.T) {
	schedules := []models.Schedule{
		{
			ContainerName: "my-app",
			DisplayName:   "My App",
			StartCron:     "0 8 * * *",
			StopCron:      "0 18 * * *",
			Enabled:       true,
		},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "test-export.yaml")

	if err := ExportToFile(schedules, path); err != nil {
		t.Fatalf("ExportToFile failed: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read exported file: %v", err)
	}
	if len(data) == 0 {
		t.Error("expected non-empty file")
	}

	parsed, err := ToSchedules(data)
	if err != nil {
		t.Fatalf("failed to parse exported YAML: %v", err)
	}
	if len(parsed) != 1 {
		t.Fatalf("expected 1 schedule, got %d", len(parsed))
	}
	if parsed[0].ContainerName != "my-app" {
		t.Errorf("expected my-app, got %s", parsed[0].ContainerName)
	}
}

func TestImportFromFile(t *testing.T) {
	yamlContent := `schedules:
  - container: redis
    start_cron: "0 9 * * *"
    stop_cron: "0 21 * * *"
    enabled: false
`
	dir := t.TempDir()
	path := filepath.Join(dir, "test-import.yaml")

	if err := os.WriteFile(path, []byte(yamlContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	schedules, err := ImportFromFile(path)
	if err != nil {
		t.Fatalf("ImportFromFile failed: %v", err)
	}
	if len(schedules) != 1 {
		t.Fatalf("expected 1 schedule, got %d", len(schedules))
	}
	if schedules[0].ContainerName != "redis" {
		t.Errorf("expected redis, got %s", schedules[0].ContainerName)
	}
	if schedules[0].Enabled != false {
		t.Errorf("expected enabled=false, got %v", schedules[0].Enabled)
	}
}

func TestImportFromFileNotFound(t *testing.T) {
	_, err := ImportFromFile("/nonexistent/path.yaml")
	if err == nil {
		t.Error("expected error for nonexistent file")
	}
}

func TestExportImportRoundTripViaFile(t *testing.T) {
	schedules := []models.Schedule{
		{
			ContainerName: "webapp",
			DisplayName:   "Web App",
			StackName:     "webstack",
			StartCron:     "0 7 * * 1-5",
			StopCron:      "0 19 * * 1-5",
			Enabled:       true,
		},
		{
			ContainerName: "worker",
			DisplayName:   "Worker",
			StartCron:     "0 8 * * *",
			StopCron:      "0 20 * * *",
			Enabled:       false,
		},
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "roundtrip.yaml")

	if err := ExportToFile(schedules, path); err != nil {
		t.Fatalf("ExportToFile failed: %v", err)
	}

	imported, err := ImportFromFile(path)
	if err != nil {
		t.Fatalf("ImportFromFile failed: %v", err)
	}

	if len(imported) != 2 {
		t.Fatalf("expected 2 schedules, got %d", len(imported))
	}
	if imported[0].ContainerName != "webapp" {
		t.Errorf("expected webapp, got %s", imported[0].ContainerName)
	}
	if imported[0].StartCron != "0 7 * * 1-5" {
		t.Errorf("expected start_cron 0 7 * * 1-5, got %s", imported[0].StartCron)
	}
	if imported[1].ContainerName != "worker" {
		t.Errorf("expected worker, got %s", imported[1].ContainerName)
	}
}

func TestToSchedulesEmptyYAML(t *testing.T) {
	result, err := ToSchedules([]byte(""))
	if err != nil {
		t.Errorf("empty YAML should parse as zero schedules, got error: %v", err)
	}
	if len(result) != 0 {
		t.Errorf("expected 0 schedules, got %d", len(result))
	}
}

func TestToSchedulesMissingStopCron(t *testing.T) {
	yaml := `schedules:
  - container: my-app
    start_cron: "0 8 * * *"
    enabled: true`
	_, err := ToSchedules([]byte(yaml))
	if err == nil {
		t.Error("expected error for missing stop_cron")
	}
}
func TestFromSchedulesAndTags(t *testing.T) {
	tagID := "tag-123"
	schedules := []models.Schedule{
		{
			ContainerName: "standalone",
			DisplayName:   "standalone",
			StartCron:     "0 9 * * *",
			StopCron:      "0 17 * * *",
			Enabled:       true,
		},
		{
			ContainerName: "my-app",
			DisplayName:   "my-app",
			StartCron:     "0 8 * * 1-5",
			StopCron:      "0 18 * * 1-5",
			Enabled:       true,
			TagID:         &tagID,
		},
	}
	tags := []models.Tag{
		{ID: tagID, Name: "business-hours", StartCron: "0 8 * * 1-5", StopCron: "0 18 * * 1-5", Enabled: true},
	}

	data := FromSchedulesAndTags(schedules, tags)
	if len(data) == 0 {
		t.Fatal("expected non-empty YAML output")
	}

	parsedSchedules, parsedTags, err := ToSchedulesAndTags(data)
	if err != nil {
		t.Fatalf("failed to parse exported YAML: %v", err)
	}
	if len(parsedSchedules) != 1 {
		t.Errorf("expected 1 direct schedule, got %d", len(parsedSchedules))
	}
	if parsedSchedules[0].ContainerName != "standalone" {
		t.Errorf("expected standalone schedule, got %s", parsedSchedules[0].ContainerName)
	}
	if len(parsedTags) != 1 {
		t.Fatalf("expected 1 tag, got %d", len(parsedTags))
	}
	if parsedTags[0].Name != "business-hours" {
		t.Errorf("expected tag name 'business-hours', got %s", parsedTags[0].Name)
	}
}

func TestToSchedulesAndTagsValidation(t *testing.T) {
	t.Run("valid tag", func(t *testing.T) {
		yaml := `tags:
  - name: business-hours
    start_cron: "0 8 * * 1-5"
    stop_cron: "0 18 * * 1-5"
    enabled: true
    containers:
      - my-app
`
		schedules, tags, err := ToSchedulesAndTags([]byte(yaml))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(schedules) != 0 {
			t.Errorf("expected 0 schedules, got %d", len(schedules))
		}
		if len(tags) != 1 {
			t.Fatalf("expected 1 tag, got %d", len(tags))
		}
		if tags[0].Name != "business-hours" {
			t.Errorf("expected tag name 'business-hours', got %s", tags[0].Name)
		}
	})

	t.Run("tag missing name", func(t *testing.T) {
		yaml := `tags:
  - start_cron: "0 8 * * 1-5"
    stop_cron: "0 18 * * 1-5"
    enabled: true
`
		_, _, err := ToSchedulesAndTags([]byte(yaml))
		if err == nil {
			t.Error("expected error for missing tag name")
		}
	})

	t.Run("tag invalid cron", func(t *testing.T) {
		yaml := `tags:
  - name: bad
    start_cron: "invalid"
    stop_cron: "0 18 * * 1-5"
    enabled: true
`
		_, _, err := ToSchedulesAndTags([]byte(yaml))
		if err == nil {
			t.Error("expected error for invalid tag cron")
		}
	})
}

// TestTagsWithOneCron: a tag needs a start or a stop cron, not both (#8), and
// survives an export/import round trip.
func TestTagsWithOneCron(t *testing.T) {
	for _, want := range []models.Tag{
		{Name: "evening-stop", StopCron: "0 19 * * *", Enabled: true},
		{Name: "morning-start", StartCron: "0 8 * * *", Enabled: true},
	} {
		_, tags, err := ToSchedulesAndTags(FromSchedulesAndTags(nil, []models.Tag{want}))
		if err != nil {
			t.Errorf("%s: %v", want.Name, err)
			continue
		}
		if len(tags) != 1 || tags[0] != want {
			t.Errorf("%s: round trip gave %+v", want.Name, tags)
		}
	}

	for name, yaml := range map[string]string{
		"neither":      "tags:\n  - name: t\n    enabled: true\n",
		"invalid stop": "tags:\n  - name: t\n    stop_cron: nope\n",
	} {
		if _, _, err := ToSchedulesAndTags([]byte(yaml)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
