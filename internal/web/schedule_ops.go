package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

// errNotFound is returned by the schedule/stack operations below when the
// given ID does not exist.
var errNotFound = errors.New("not found")

// The operations in this file are the single place where a schedule or stack
// change is applied to the store, the cron runner and the on-demand managers.
// Single-row handlers and bulk handlers both go through them, so the two paths
// cannot drift apart.
//
// Deletes go to the store first: if that fails the entry is still listed, so its
// cron jobs must keep running.

// releaseOnDemand stops tracking a container after one of its wake-on-access
// schedules is gone. Tracking is per container, so if another schedule still
// needs it, that one takes over. Call it after changing the store: the lock then
// ensures that the last of several overlapping calls sees the final state.
func (s *Server) releaseOnDemand(ctx context.Context, containerName string) {
	s.ondemandMu.Lock()
	defer s.ondemandMu.Unlock()
	s.ondemand.Unwatch(containerName)
	remaining, err := s.store.GetOnDemandSchedule(ctx, containerName)
	if err == nil {
		s.ondemand.Watch(remaining)
	} else if !errors.Is(err, sql.ErrNoRows) {
		slog.Error("failed to look up remaining on-demand schedule", "container", containerName, "error", err)
	}
}

// deleteScheduleByID removes a container schedule and everything that runs
// on its behalf: its cron jobs and, if on-demand, its idle tracker.
func (s *Server) deleteScheduleByID(ctx context.Context, id string) error {
	schedule, err := s.store.GetSchedule(ctx, id)
	if err != nil {
		return errNotFound
	}
	if err := s.store.DeleteSchedule(ctx, id); err != nil {
		return fmt.Errorf("delete schedule %s: %w", id, err)
	}
	s.scheduler.RemoveSchedule(id)
	if schedule.OnDemandEnabled {
		s.releaseOnDemand(ctx, schedule.ContainerName)
	}
	return nil
}

// setScheduleEnabled sets a container schedule's enabled flag and registers
// or unregisters its cron jobs to match. Setting the current value is fine.
func (s *Server) setScheduleEnabled(ctx context.Context, id string, enabled bool) (*models.Schedule, error) {
	if _, err := s.store.GetSchedule(ctx, id); err != nil {
		return nil, errNotFound
	}
	updated, err := s.store.SetScheduleEnabled(ctx, id, enabled)
	if err != nil {
		return nil, fmt.Errorf("set schedule %s enabled=%t: %w", id, enabled, err)
	}
	s.scheduler.RemoveSchedule(id)
	if updated.Enabled {
		if err := s.scheduler.AddSchedule(updated); err != nil {
			slog.Warn("failed to re-add schedule to cron runner", "schedule_id", id, "error", err)
		}
	}
	return updated, nil
}

// deleteStackByID removes a stack schedule, its cron jobs and its on-demand
// tracker.
func (s *Server) deleteStackByID(ctx context.Context, id string) error {
	if _, err := s.store.GetStack(ctx, id); err != nil {
		return errNotFound
	}
	if err := s.store.DeleteStack(ctx, id); err != nil {
		return fmt.Errorf("delete stack %s: %w", id, err)
	}
	s.scheduler.RemoveStack(id)
	s.stackOndemand.RemoveStack(id)
	return nil
}

// deleteTagByID removes a tag, the schedules it created, their cron jobs and
// their idle trackers.
func (s *Server) deleteTagByID(ctx context.Context, id string) error {
	if _, err := s.store.GetTag(ctx, id); err != nil {
		return errNotFound
	}
	schedules, err := s.store.ListSchedulesByTag(ctx, id)
	if err != nil {
		return fmt.Errorf("list schedules of tag %s: %w", id, err)
	}
	if err := s.store.DeleteTag(ctx, id); err != nil {
		return fmt.Errorf("delete tag %s: %w", id, err)
	}
	for _, sched := range schedules {
		s.scheduler.RemoveSchedule(sched.ID)
		if sched.OnDemandEnabled {
			s.releaseOnDemand(ctx, sched.ContainerName)
		}
	}
	return nil
}

// setStackEnabled sets a stack's enabled flag and brings its cron jobs and
// on-demand tracker in line. Existing cron entries are always removed first:
// scheduler.AddStack appends, so re-enabling an enabled stack would otherwise
// register its jobs twice.
func (s *Server) setStackEnabled(ctx context.Context, id string, enabled bool) (*models.Stack, error) {
	if _, err := s.store.GetStack(ctx, id); err != nil {
		return nil, errNotFound
	}
	updated, err := s.store.SetStackEnabled(ctx, id, enabled)
	if err != nil {
		return nil, fmt.Errorf("set stack %s enabled=%t: %w", id, enabled, err)
	}
	s.scheduler.RemoveStack(id)
	s.stackOndemand.RemoveStack(id)
	if updated.Enabled {
		if err := s.scheduler.AddStack(updated); err != nil {
			slog.Warn("failed to re-register stack cron", "stack", updated.Name, "error", err)
		}
		if updated.OnDemandEnabled {
			s.stackOndemand.AddStack(updated)
		}
	}
	return updated, nil
}
