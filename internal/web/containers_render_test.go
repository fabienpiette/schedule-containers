package web

import (
	"bytes"
	"html/template"
	"strings"
	"testing"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

// TestBuildContainerViewsMultipleTags: a container with schedules from two
// tags must expose both tags (sorted by name), and offer only the remaining
// tags for assignment. Regression for issue #2.
func TestBuildContainerViewsMultipleTags(t *testing.T) {
	weekday, weekend := "t-weekday", "t-weekend"
	tags := []models.Tag{
		{ID: weekend, Name: "weekend"},
		{ID: weekday, Name: "weekday"},
		{ID: "t-night", Name: "night"},
	}
	schedules := []models.Schedule{
		{ContainerName: "app", TagID: &weekend},
		{ContainerName: "app", TagID: &weekday},
		{ContainerName: "app"}, // manual schedule: not a tag
	}
	containers := []models.Container{{Name: "app"}, {Name: "db"}}

	views := buildContainerViews(containers, schedules, tags, nil)

	app := views[0]
	if got := tagNames(app.Tags); got != "weekday,weekend" {
		t.Errorf("app tags = %q, want weekday,weekend", got)
	}
	if got := tagNames(app.AvailableTags); got != "night" {
		t.Errorf("app available tags = %q, want night", got)
	}
	db := views[1]
	if len(db.Tags) != 0 {
		t.Errorf("db tags = %v, want none", db.Tags)
	}
	if got := tagNames(db.AvailableTags); got != "night,weekday,weekend" {
		t.Errorf("db available tags = %q, want all three", got)
	}
}

func tagNames(opts []TagOption) string {
	names := make([]string, len(opts))
	for i, o := range opts {
		names[i] = o.Name
	}
	return strings.Join(names, ",")
}

// TestContainerRowRendersEveryTag: the row partial (used by htmx refreshes)
// shows a badge and a remove button per tag, plus an apply control limited
// to the tags not yet assigned.
func TestContainerRowRendersEveryTag(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS, "templates/partials.html"))
	cv := ContainerView{
		Name:          "app",
		State:         "running",
		Tags:          []TagOption{{ID: "t-weekday", Name: "weekday"}, {ID: "t-weekend", Name: "weekend"}},
		AvailableTags: []TagOption{{ID: "t-night", Name: "night"}},
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "container-row", cv); err != nil {
		t.Fatalf("render container-row: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		">weekday<", ">weekend<",
		"/api/tags/t-weekday/containers/app",
		"/api/tags/t-weekend/containers/app",
		`<option value="t-night">night</option>`,
		`assignTag(event, 'app')`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("container-row missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, `<option value="t-weekday"`) {
		t.Error("already-applied tag must not be offered again")
	}
}

// TestContainerRowNoApplyWhenAllTagsUsed: with nothing left to assign, the
// apply form is hidden.
func TestContainerRowNoApplyWhenAllTagsUsed(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS, "templates/partials.html"))
	cv := ContainerView{Name: "app", Tags: []TagOption{{ID: "t1", Name: "only"}}}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "container-row", cv); err != nil {
		t.Fatalf("render container-row: %v", err)
	}
	if strings.Contains(buf.String(), "assignTag(") {
		t.Error("apply form rendered with no tag left to assign")
	}
}

// TestContainerRowRemoveTagTargetsRow: the remove-tag response is a single
// container-row fragment, so the button must swap it into its own row. An
// untargeted request (htmx.ajax with no target) swaps into <body> and wipes
// the page (PR #6 review).
func TestContainerRowRemoveTagTargetsRow(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS, "templates/partials.html"))
	cv := ContainerView{Name: "app", Tags: []TagOption{{ID: "t1", Name: "weekday"}}}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "container-row", cv); err != nil {
		t.Fatalf("render container-row: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		`hx-delete="/api/tags/t1/containers/app"`,
		`hx-target="closest tr"`,
		`hx-swap="outerHTML"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("container-row missing %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "htmx.ajax(") {
		t.Error("remove-tag must not use an untargeted htmx.ajax call")
	}
}

// TestTagFormExcludedFromTableSearch: the "Add tag…" dropdown lists tags the
// container does NOT have, so setupTable must skip it when searching and
// sorting, or every container matches every tag name (PR #6 review).
func TestTagFormExcludedFromTableSearch(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS, "templates/partials.html"))
	cv := ContainerView{Name: "app", AvailableTags: []TagOption{{ID: "t1", Name: "weekend"}}}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "container-row", cv); err != nil {
		t.Fatalf("render container-row: %v", err)
	}
	if !strings.Contains(buf.String(), `<form class="inline-form" data-search-ignore`) {
		t.Errorf("tag form must carry data-search-ignore\n%s", buf.String())
	}

	layout, err := embeddedFS.ReadFile("templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(layout), "[data-search-ignore]") {
		t.Error("setupTable must strip [data-search-ignore] elements before matching")
	}
}

// TestContainerRowCellsNamedForCardLayout: below 768px the containers table
// becomes one card per container (issue #7). The CSS grid places each cell
// by its class, so every cell of the row must carry one.
func TestContainerRowCellsNamedForCardLayout(t *testing.T) {
	tmpl := template.Must(template.New("").Funcs(templateFuncs).ParseFS(embeddedFS, "templates/partials.html"))
	cv := ContainerView{Name: "app", Image: "alpine", State: "running", StackName: "web",
		Tags: []TagOption{{ID: "t1", Name: "weekday"}}}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "container-row", cv); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	cells := []string{"cell-name", "cell-image", "cell-state", "cell-stack", "cell-tags", "cell-actions"}
	for _, c := range cells {
		if !strings.Contains(html, `<td class="`+c) {
			t.Errorf("row has no <td class=%q>:\n%s", c, html)
		}
	}
	if n := strings.Count(html, "<td"); n != len(cells) {
		t.Errorf("row has %d cells, want %d", n, len(cells))
	}
}
