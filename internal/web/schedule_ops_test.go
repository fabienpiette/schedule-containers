package web

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

func TestDeleteScheduleByID_UnwatchesOnDemand(t *testing.T) {
	srv, mock, spy := setupTestServerWithOnDemand(t)
	ctx := context.Background()
	created, _ := srv.store.CreateSchedule(ctx, &models.Schedule{
		ContainerName: "web", StartCron: "0 8 * * *", StopCron: "0 18 * * *",
		Enabled: true, OnDemandEnabled: true,
	})

	if err := srv.deleteScheduleByID(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !slices.Equal(spy.unwatched, []string{"web"}) {
		t.Errorf("unwatched = %v, want [web]", spy.unwatched)
	}
	if !slices.Contains(mock.removed, created.ID) {
		t.Errorf("schedule not removed from scheduler: %v", mock.removed)
	}
	if _, err := srv.store.GetSchedule(ctx, created.ID); err == nil {
		t.Error("schedule still in store")
	}
}

func TestDeleteScheduleByID_Unknown(t *testing.T) {
	srv, _, _ := setupTestServerWithOnDemand(t)
	err := srv.deleteScheduleByID(context.Background(), "missing")
	if !errors.Is(err, errNotFound) {
		t.Errorf("err = %v, want errNotFound", err)
	}
}

func TestSetScheduleEnabled_RegistersOnlyWhenEnabled(t *testing.T) {
	srv, mock, _ := setupTestServerWithOnDemand(t)
	ctx := context.Background()
	created, _ := srv.store.CreateSchedule(ctx, &models.Schedule{
		ContainerName: "app", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true,
	})

	if _, err := srv.setScheduleEnabled(ctx, created.ID, false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if !slices.Contains(mock.removed, created.ID) {
		t.Error("disable did not remove schedule from scheduler")
	}
	if _, ok := mock.schedules[created.ID]; ok {
		t.Error("disabled schedule still registered")
	}

	got, err := srv.setScheduleEnabled(ctx, created.ID, true)
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !got.Enabled {
		t.Error("returned schedule not enabled")
	}
	if _, ok := mock.schedules[created.ID]; !ok {
		t.Error("enabled schedule not registered")
	}
}

func TestSetStackEnabled_OnDemand(t *testing.T) {
	srv, mock, spy := setupTestServerWithOnDemand(t)
	ctx := context.Background()
	created, _ := srv.store.CreateStack(ctx, &models.Stack{
		Name: "media", StartCron: "0 8 * * *", StopCron: "0 18 * * *",
		Enabled: true, OnDemandEnabled: true,
	})

	if _, err := srv.setStackEnabled(ctx, created.ID, false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if !slices.Contains(mock.stacksRemoved, created.ID) || !slices.Contains(spy.stacksRemoved, created.ID) {
		t.Errorf("disable: scheduler removed %v, on-demand removed %v", mock.stacksRemoved, spy.stacksRemoved)
	}

	if _, err := srv.setStackEnabled(ctx, created.ID, true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !slices.Contains(mock.stacksAdded, created.ID) || !slices.Contains(spy.stacksAdded, created.ID) {
		t.Errorf("enable: scheduler added %v, on-demand added %v", mock.stacksAdded, spy.stacksAdded)
	}
}

// Enabling an already-enabled stack must not register its cron jobs twice:
// scheduler.AddStack appends entries, so the old ones have to go first.
func TestSetStackEnabled_ReenableRemovesBeforeAdd(t *testing.T) {
	srv, mock, _ := setupTestServerWithOnDemand(t)
	ctx := context.Background()
	created, _ := srv.store.CreateStack(ctx, &models.Stack{
		Name: "media", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true,
	})

	if _, err := srv.setStackEnabled(ctx, created.ID, true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if !slices.Contains(mock.stacksRemoved, created.ID) {
		t.Error("re-enable did not remove existing cron entries before adding")
	}
	if !slices.Contains(mock.stacksAdded, created.ID) {
		t.Error("re-enable did not register the stack")
	}
}

func TestDeleteStackByID(t *testing.T) {
	srv, mock, spy := setupTestServerWithOnDemand(t)
	ctx := context.Background()
	created, _ := srv.store.CreateStack(ctx, &models.Stack{
		Name: "media", StartCron: "0 8 * * *", StopCron: "0 18 * * *", Enabled: true,
	})

	if err := srv.deleteStackByID(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !slices.Contains(mock.stacksRemoved, created.ID) || !slices.Contains(spy.stacksRemoved, created.ID) {
		t.Errorf("scheduler removed %v, on-demand removed %v", mock.stacksRemoved, spy.stacksRemoved)
	}
	if _, err := srv.store.GetStack(ctx, created.ID); err == nil {
		t.Error("stack still in store")
	}
	if err := srv.deleteStackByID(ctx, "missing"); !errors.Is(err, errNotFound) {
		t.Errorf("unknown id: err = %v, want errNotFound", err)
	}
}
