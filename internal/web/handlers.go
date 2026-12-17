package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/fabienpiette/schedule-containers/internal/models"
	"github.com/fabienpiette/schedule-containers/internal/ondemand"
)

type PageBase struct {
	CurrentUser *models.User
}

type ScheduleView struct {
	ID                string
	ContainerName     string
	DisplayName       string
	StackName         string
	StackScheduleName string
	StartCron         string
	StopCron          string
	Enabled           bool
	OnDemandEnabled   bool
	OnDemandURL       string
	IdleTimeoutSec    int
	StartupDelaySec   int
	TagName           string
}

type WakeData struct {
	Title         string
	ContainerName string
	OnDemandURL   string
}

type ContainerView struct {
	ID             string
	Name           string
	Image          string
	State          string
	Status         string
	StackName      string
	StackScheduled bool
	Tags           []TagOption // tags applied to this container, by name
	AvailableTags  []TagOption // tags that can still be applied, by name
}

type PresetView struct {
	ID          string
	Label       string
	Expression  string
	Category    string
	Description string
}

type TagView struct {
	ID             string
	Name           string
	StartCron      string
	StopCron       string
	Enabled        bool
	ContainerCount int
	Containers     []string
}

type TagOption struct {
	ID   string
	Name string
}

type ContainersData struct {
	PageBase
	Title      string
	Containers []ContainerView
}

type SchedulesData struct {
	PageBase
	Title          string
	Containers     []ContainerView
	Schedules      []ScheduleView
	Stacks         []StackView
	Mode           string
	RunningCount   int
	StoppedCount   int
	SchedulesCount int
}

type PresetsData struct {
	PageBase
	Title   string
	Presets []PresetView
}

type StackView struct {
	models.Stack
	ContainerCount int
}

type TagsData struct {
	PageBase
	Title           string
	Tags            []TagView
	Containers      []string
	ContainerStates map[string]string
}

type LogRulesData struct {
	PageBase
	Title      string
	Rules      []models.LogRule
	Containers []string
}

func buildTagCache(tags []models.Tag) map[string]string {
	cache := make(map[string]string, len(tags))
	for _, tag := range tags {
		cache[tag.ID] = tag.Name
	}
	return cache
}

// countScheduledStates counts running and stopped containers that a schedule
// covers, either by their own schedule or through their compose stack's.
// Disabled schedules count too: the strip shows what is scheduled, not what
// will fire.
func countScheduledStates(containers []models.Container, schedules []models.Schedule, stacks []models.Stack) (running, stopped int) {
	scheduled := make(map[string]bool, len(schedules))
	for _, sched := range schedules {
		scheduled[sched.ContainerName] = true
	}
	stackScheduled := make(map[string]bool, len(stacks))
	for _, st := range stacks {
		stackScheduled[st.Name] = true
	}
	for _, c := range containers {
		if !scheduled[c.Name] && (c.StackName == "" || !stackScheduled[c.StackName]) {
			continue
		}
		if c.State == "running" {
			running++
		} else {
			stopped++
		}
	}
	return running, stopped
}

func buildStackNameSet(stacks []models.Stack) map[string]bool {
	set := make(map[string]bool, len(stacks))
	for _, st := range stacks {
		if st.Enabled {
			set[st.Name] = true
		}
	}
	return set
}

func buildScheduleViews(schedules []models.Schedule, tagCache map[string]string, stackNameSet map[string]bool) []ScheduleView {
	views := make([]ScheduleView, len(schedules))
	for i, sched := range schedules {
		sv := ScheduleView{
			ID:              sched.ID,
			ContainerName:   sched.ContainerName,
			DisplayName:     sched.DisplayName,
			StackName:       sched.StackName,
			StartCron:       sched.StartCron,
			StopCron:        sched.StopCron,
			Enabled:         sched.Enabled,
			OnDemandEnabled: sched.OnDemandEnabled,
			OnDemandURL:     sched.OnDemandURL,
			IdleTimeoutSec:  sched.IdleTimeoutSec,
			StartupDelaySec: sched.StartupDelaySec,
		}
		if sched.TagID != nil {
			sv.TagName = tagCache[*sched.TagID]
		}
		if sched.StackName != "" && stackNameSet[sched.StackName] {
			sv.StackScheduleName = sched.StackName
		}
		views[i] = sv
	}
	return views
}

func buildContainerViews(containers []models.Container, schedules []models.Schedule, tags []models.Tag, stackNameSet map[string]bool) []ContainerView {
	allTags := sortedTagOptions(tags)
	// A container gets one tag-derived schedule per tag, so collect them all.
	applied := make(map[string]map[string]bool)
	for _, sched := range schedules {
		if sched.TagID == nil {
			continue
		}
		if applied[sched.ContainerName] == nil {
			applied[sched.ContainerName] = make(map[string]bool)
		}
		applied[sched.ContainerName][*sched.TagID] = true
	}
	views := make([]ContainerView, len(containers))
	for i, c := range containers {
		cv := ContainerView{
			ID:             c.ID,
			Name:           c.Name,
			Image:          c.Image,
			State:          c.State,
			Status:         c.Status,
			StackName:      c.StackName,
			StackScheduled: stackNameSet[c.StackName],
		}
		for _, t := range allTags {
			if applied[c.Name][t.ID] {
				cv.Tags = append(cv.Tags, t)
			} else {
				cv.AvailableTags = append(cv.AvailableTags, t)
			}
		}
		views[i] = cv
	}
	return views
}

func sortedTagOptions(tags []models.Tag) []TagOption {
	opts := make([]TagOption, len(tags))
	for i, t := range tags {
		opts[i] = TagOption{ID: t.ID, Name: t.Name}
	}
	slices.SortFunc(opts, func(a, b TagOption) int { return cmp.Compare(a.Name, b.Name) })
	return opts
}

func (s *Server) buildSingleContainerView(ctx context.Context, ctr *models.Container) ContainerView {
	schedules, _ := s.store.ListSchedules(ctx)
	tags, _ := s.store.ListTags(ctx)
	stacks, _ := s.store.ListStacks(ctx)
	return buildContainerViews([]models.Container{*ctr}, schedules, tags, buildStackNameSet(stacks))[0]
}

func (s *Server) handleContainers(w http.ResponseWriter, r *http.Request) {
	containers, _ := s.docker.ListContainers(r.Context())
	schedules, _ := s.store.ListSchedules(r.Context())
	tags, _ := s.store.ListTags(r.Context())
	stacks, _ := s.store.ListStacks(r.Context())

	views := buildContainerViews(containers, schedules, tags, buildStackNameSet(stacks))
	slices.SortFunc(views, func(a, b ContainerView) int { return cmp.Compare(a.Name, b.Name) })

	s.renderPage(w, "containers.html", ContainersData{
		PageBase:   PageBase{CurrentUser: UserFromContext(r.Context())},
		Title:      "Containers",
		Containers: views,
	})
}

func (s *Server) handleSchedulesNew(w http.ResponseWriter, r *http.Request) {
	containers, _ := s.docker.ListContainers(r.Context())
	schedules, _ := s.store.ListSchedules(r.Context())
	tags, _ := s.store.ListTags(r.Context())
	stacks, _ := s.store.ListStacks(r.Context())

	tagCache := buildTagCache(tags)
	stackNameSet := buildStackNameSet(stacks)
	containerViews := make([]ContainerView, len(containers))
	for i, c := range containers {
		containerViews[i] = ContainerView{ID: c.ID, Name: c.Name}
	}
	slices.SortFunc(containerViews, func(a, b ContainerView) int { return cmp.Compare(a.Name, b.Name) })

	countByStack := make(map[string]int)
	for _, c := range containers {
		if c.StackName != "" {
			countByStack[c.StackName]++
		}
	}
	stackViews := make([]StackView, len(stacks))
	for i, st := range stacks {
		stackViews[i] = StackView{
			Stack:          st,
			ContainerCount: countByStack[st.Name],
		}
	}
	slices.SortFunc(stackViews, func(a, b StackView) int { return cmp.Compare(a.Name, b.Name) })

	runningCount, stoppedCount := countScheduledStates(containers, schedules, stacks)

	mode := r.URL.Query().Get("mode")

	scheduleViews := buildScheduleViews(schedules, tagCache, stackNameSet)
	slices.SortFunc(scheduleViews, func(a, b ScheduleView) int { return cmp.Compare(a.DisplayName, b.DisplayName) })

	s.renderPage(w, "schedules.html", SchedulesData{
		PageBase:       PageBase{CurrentUser: UserFromContext(r.Context())},
		Title:          "Schedules",
		Containers:     containerViews,
		Schedules:      scheduleViews,
		Stacks:         stackViews,
		Mode:           mode,
		RunningCount:   runningCount,
		StoppedCount:   stoppedCount,
		SchedulesCount: len(schedules) + len(stacks),
	})
}

func (s *Server) handlePresets(w http.ResponseWriter, r *http.Request) {
	presets := s.presetService.List()
	presetViews := make([]PresetView, len(presets))
	for i, p := range presets {
		presetViews[i] = PresetView{
			ID:          p.ID,
			Label:       p.Label,
			Expression:  p.Expression,
			Category:    p.Category,
			Description: p.Description,
		}
	}
	s.renderPage(w, "presets.html", PresetsData{
		PageBase: PageBase{CurrentUser: UserFromContext(r.Context())},
		Title:    "Presets",
		Presets:  presetViews,
	})
}

func (s *Server) handleTags(w http.ResponseWriter, r *http.Request) {
	tags, _ := s.store.ListTags(r.Context())
	containers, _ := s.docker.ListContainers(r.Context())

	containerNames := make([]string, len(containers))
	containerStates := make(map[string]string, len(containers))
	for i, c := range containers {
		containerNames[i] = c.Name
		containerStates[c.Name] = c.State
	}
	slices.Sort(containerNames)

	tagViews := make([]TagView, len(tags))
	for i, tag := range tags {
		schedules, _ := s.store.ListSchedulesByTag(r.Context(), tag.ID)
		tagContainers := make([]string, len(schedules))
		for j, sched := range schedules {
			tagContainers[j] = sched.ContainerName
		}
		slices.Sort(tagContainers)
		tagViews[i] = TagView{
			ID:             tag.ID,
			Name:           tag.Name,
			StartCron:      tag.StartCron,
			StopCron:       tag.StopCron,
			Enabled:        tag.Enabled,
			ContainerCount: len(schedules),
			Containers:     tagContainers,
		}
	}

	slices.SortFunc(tagViews, func(a, b TagView) int { return cmp.Compare(a.Name, b.Name) })

	s.renderPage(w, "tags.html", TagsData{
		PageBase:        PageBase{CurrentUser: UserFromContext(r.Context())},
		Title:           "Tags",
		Tags:            tagViews,
		Containers:      containerNames,
		ContainerStates: containerStates,
	})
}

func (s *Server) handleWake(w http.ResponseWriter, r *http.Request) {
	containerName := chi.URLParam(r, "name")

	result, err := s.ondemand.WakeContainer(r.Context(), containerName)
	if err != nil {
		if errors.Is(err, ondemand.ErrScheduleNotFound) {
			// Fall through: try as a stack name (e.g. user accessing /wake/{stackName}/).
			result, err = s.stackOndemand.WakeStack(r.Context(), containerName)
			if err != nil {
				if errors.Is(err, ondemand.ErrStackNotFound) {
					http.Error(w, "no on-demand schedule found for "+containerName, http.StatusNotFound)
					return
				}
				slog.Error("wake stack failed", "stack", containerName, "error", err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		} else {
			slog.Error("wake container failed", "container", containerName, "error", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	if result.Running {
		http.Redirect(w, r, result.OnDemandURL, http.StatusFound)
		return
	}

	s.renderStandalone(w, "wake.html", WakeData{
		Title:         "Waking " + containerName,
		ContainerName: containerName,
		OnDemandURL:   result.OnDemandURL,
	})
}

func (s *Server) handleWakeStatus(w http.ResponseWriter, r *http.Request) {
	containerName := chi.URLParam(r, "name")

	result, err := s.ondemand.CheckHealth(r.Context(), containerName)
	if err != nil {
		if errors.Is(err, ondemand.ErrScheduleNotFound) {
			// Fall through: try as a stack name.
			result, err = s.stackOndemand.CheckStackHealth(r.Context(), containerName)
			if err != nil {
				if errors.Is(err, ondemand.ErrStackNotFound) {
					http.Error(w, "no on-demand schedule found for "+containerName, http.StatusNotFound)
					return
				}
				slog.Error("stack health check failed", "stack", containerName, "error", err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		} else {
			slog.Error("health check failed", "container", containerName, "error", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}

	if r.Header.Get("HX-Request") == "true" || wantsHTML(r) {
		if result.Healthy {
			w.Header().Set("HX-Redirect", result.OnDemandURL)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<span class="log-line">service not ready yet — polling</span>`)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"healthy": result.Healthy,
		"url":     result.OnDemandURL,
	})
}

func (s *Server) handleWakeStack(w http.ResponseWriter, r *http.Request) {
	stackName := chi.URLParam(r, "name")

	result, err := s.stackOndemand.WakeStack(r.Context(), stackName)
	if err != nil {
		if errors.Is(err, ondemand.ErrStackNotFound) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		slog.Error("wake stack failed", "stack", stackName, "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if result.Running {
		http.Redirect(w, r, result.OnDemandURL, http.StatusFound)
		return
	}

	s.renderStandalone(w, "wake.html", WakeData{
		Title:         "Waking " + stackName,
		ContainerName: stackName,
		OnDemandURL:   result.OnDemandURL,
	})
}

func (s *Server) handleWakeStackStatus(w http.ResponseWriter, r *http.Request) {
	stackName := chi.URLParam(r, "name")

	result, err := s.stackOndemand.CheckStackHealth(r.Context(), stackName)
	if err != nil {
		if errors.Is(err, ondemand.ErrStackNotFound) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		slog.Error("stack health check failed", "stack", stackName, "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Header.Get("HX-Request") == "true" || wantsHTML(r) {
		if result.Healthy {
			w.Header().Set("HX-Redirect", result.OnDemandURL)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<span class="log-line">service not ready yet — polling</span>`)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"healthy": result.Healthy,
		"url":     result.OnDemandURL,
	})
}

// handleLogRules renders the log-restart-rules page.
func (s *Server) handleLogRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.store.ListLogRules(r.Context())
	if err != nil {
		http.Error(w, "failed to list log rules", http.StatusInternalServerError)
		return
	}
	containers, _ := s.docker.ListContainers(r.Context())

	containerNames := make([]string, len(containers))
	for i, c := range containers {
		containerNames[i] = c.Name
	}
	slices.Sort(containerNames)

	s.renderPage(w, "log_rules.html", LogRulesData{
		PageBase:   PageBase{CurrentUser: UserFromContext(r.Context())},
		Title:      "Log Rules",
		Rules:      rules,
		Containers: containerNames,
	})
}
