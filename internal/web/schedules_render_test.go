package web

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

// TestSchedulesContentRenders exercises the full schedules "content" template
// end-to-end: the slim stat strip, the tab panels, and both partial tbodies
// (which call humanCron). It guards against template wiring regressions.
func TestSchedulesContentRenders(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS,
		"templates/layout.html",
		"templates/partials.html",
		"templates/schedules.html",
	))

	data := SchedulesData{
		PageBase:       PageBase{CurrentUser: &models.User{Role: models.RoleAdmin}},
		Title:          "Schedules",
		RunningCount:   6,
		StoppedCount:   3,
		SchedulesCount: 27,
		Mode:           "container",
		Schedules: []ScheduleView{{
			ID:          "s1",
			DisplayName: "gitea",
			StartCron:   "0 8 * * 1-5",
			StopCron:    "0 18 * * 1-5",
			TagName:     "business-hours",
			Enabled:     true,
		}},
		Stacks: []StackView{{
			Stack: models.Stack{
				ID:        "k1",
				Name:      "media",
				StartCron: "0 7 * * *",
				StopCron:  "0 0 * * *",
				Enabled:   true,
			},
			ContainerCount: 4,
		}},
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "content", data); err != nil {
		t.Fatalf("render schedules content: %v", err)
	}
	out := buf.String()

	for _, want := range []string{
		"Weekdays 08:00", // humanized container start
		"Weekdays 18:00", // humanized container stop
		"Daily 07:00",    // humanized stack start
		`id="panel-containers"`,
		`id="panel-stacks"`,
		"stat-strip",
		`class="row-select" value="s1"`,
		`class="row-select" value="k1"`,
		`id="bulk-bar-containers"`,
		`id="bulk-bar-stacks"`,
		`data-bulk="delete"`,
		"/bulk-",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered content missing %q", want)
		}
	}
}

// TestPresetTbodyRenders guards the preset auto-refresh fragment: the
// preset-tbody partial must render rows with the delete action wired to a
// tbody refresh (not a row-level swap or page reload).
func TestPresetTbodyRenders(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS,
		"templates/layout.html", "templates/partials.html", "templates/presets.html",
	))
	data := PresetsData{Presets: []PresetView{
		{ID: "p1", Label: "Weekday mornings", Expression: "0 8 * * 1-5", Category: "Custom"},
		{ID: "p2", Label: "Hourly", Expression: "0 * * * *", Category: "Common"},
	}}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "preset-tbody", data); err != nil {
		t.Fatalf("render preset-tbody: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, "0 8 * * 1-5") {
		t.Errorf("preset-tbody missing custom preset expression")
	}
	if !strings.Contains(out, "deleteItem('/api/presets/p1','#preset-tbody')") {
		t.Errorf("custom preset delete should trigger a tbody refresh")
	}
	// Embedded (non-Custom) presets must not be deletable.
	if strings.Contains(out, "Delete preset 'Hourly'") {
		t.Errorf("embedded preset should not have a delete button")
	}
}

// renderSchedulesAs renders the schedules page content for a user with the
// given role (nil role = no user).
func renderSchedulesAs(t *testing.T, role *models.Role) string {
	t.Helper()
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS,
		"templates/layout.html", "templates/partials.html", "templates/schedules.html",
	))
	data := SchedulesData{
		Mode:      "container",
		Schedules: []ScheduleView{{ID: "s1", DisplayName: "gitea", StartCron: "0 8 * * *", StopCron: "0 18 * * *"}},
	}
	if role != nil {
		data.PageBase.CurrentUser = &models.User{Role: *role}
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "content", data); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func TestSchedulesBulkBarWriter(t *testing.T) {
	role := models.RoleWriter
	out := renderSchedulesAs(t, &role)
	if !strings.Contains(out, `data-bulk="disable"`) {
		t.Error("writer should see bulk Disable")
	}
	if strings.Contains(out, `data-bulk="delete"`) {
		t.Error("writer must not see bulk Delete")
	}
}

func TestSchedulesBulkBarReader(t *testing.T) {
	role := models.RoleReader
	for name, out := range map[string]string{
		"reader":  renderSchedulesAs(t, &role),
		"no user": renderSchedulesAs(t, nil),
	} {
		if strings.Contains(out, "bulk-bar-") {
			t.Errorf("%s: bulk bar rendered", name)
		}
		if strings.Contains(out, "selectable") {
			t.Errorf("%s: table marked selectable", name)
		}
	}
}

func TestAtLeastNilUser(t *testing.T) {
	if atLeast(nil, "reader") {
		t.Error("atLeast(nil, reader) = true, want false")
	}
	if !atLeast(&models.User{Role: models.RoleAdmin}, "writer") {
		t.Error("admin should be at least writer")
	}
}

// TestRowsShowPlaceholderForMissingCron: a schedule with only one cron must say
// so instead of rendering a bare start or stop icon (issue #10). Every row kind
// shares the same partial, so tags are covered too.
func TestRowsShowPlaceholderForMissingCron(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS, "templates/partials.html"))
	const noStart, noStop = `title="No start cron"`, `title="No stop cron"`
	const cron = "0 0 * * *"

	rows := map[string]func(start, stop string) any{
		"schedule-row": func(start, stop string) any { return ScheduleView{ID: "x", StartCron: start, StopCron: stop} },
		"tag-row":      func(start, stop string) any { return TagView{ID: "x", StartCron: start, StopCron: stop} },
		"stack-row": func(start, stop string) any {
			return StackView{Stack: models.Stack{ID: "x", StartCron: start, StopCron: stop}}
		},
	}
	for name, view := range rows {
		for _, tc := range []struct {
			start, stop         string
			wantStart, wantStop bool // placeholder expected on that side
			rawCrons            int
		}{
			{"", cron, true, false, 1},
			{cron, "", false, true, 1},
			{cron, cron, false, false, 2},
		} {
			var buf bytes.Buffer
			if err := tmpl.ExecuteTemplate(&buf, name, view(tc.start, tc.stop)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out := buf.String()
			if got := strings.Contains(out, noStart); got != tc.wantStart {
				t.Errorf("%s start=%q stop=%q: start placeholder = %v, want %v", name, tc.start, tc.stop, got, tc.wantStart)
			}
			if got := strings.Contains(out, noStop); got != tc.wantStop {
				t.Errorf("%s start=%q stop=%q: stop placeholder = %v, want %v", name, tc.start, tc.stop, got, tc.wantStop)
			}
			if got := strings.Count(out, `<span class="cron">`); got != tc.rawCrons {
				t.Errorf("%s start=%q stop=%q: %d raw crons, want %d", name, tc.start, tc.stop, got, tc.rawCrons)
			}
		}
	}
}

// TestScheduleDialogHasTagPicker guards the tag picker: it belongs to the
// container form, not the stack form, since tags only apply to containers.
func TestScheduleDialogHasTagPicker(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS,
		"templates/layout.html", "templates/partials.html", "templates/schedules.html",
	))
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "content", SchedulesData{
		PageBase: PageBase{CurrentUser: &models.User{Role: models.RoleAdmin}},
	}); err != nil {
		t.Fatalf("render schedules content: %v", err)
	}
	out := buf.String()

	last := -1
	for _, want := range []string{
		`id="schedule-form"`, `id="container_name"`, `id="tag-picker"`, `id="start_cron"`, `id="stack-form"`,
	} {
		pos := strings.Index(out, want)
		if pos <= last {
			t.Fatalf("%s missing or out of order", want)
		}
		last = pos
	}
	if n := strings.Count(out, `id="tag-picker"`); n != 1 {
		t.Errorf("want one tag picker, got %d", n)
	}
}
