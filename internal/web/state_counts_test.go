package web

import (
	"testing"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

func TestCountScheduledStates(t *testing.T) {
	containers := []models.Container{
		{Name: "solo", State: "running"},
		{Name: "solo-off", State: "exited"},
		{Name: "app-web", State: "running", StackName: "app"},
		{Name: "app-db", State: "exited", StackName: "app"},
		{Name: "paused-stack-web", State: "running", StackName: "paused"},
		{Name: "unscheduled", State: "running"},
		{Name: "other-stack", State: "running", StackName: "other"},
	}
	schedules := []models.Schedule{
		{ContainerName: "solo"},
		{ContainerName: "solo-off"},
		{ContainerName: "app-web"}, // also in a scheduled stack: count once
	}
	stacks := []models.Stack{
		{Name: "app", Enabled: true},
		{Name: "paused", Enabled: false}, // disabled schedules still count, like per-container ones
	}

	running, stopped := countScheduledStates(containers, schedules, stacks)
	if running != 3 || stopped != 2 {
		t.Fatalf("got running=%d stopped=%d, want running=3 stopped=2", running, stopped)
	}
}

func TestCountScheduledStatesStackOnly(t *testing.T) {
	containers := []models.Container{
		{Name: "a", State: "running", StackName: "s"},
		{Name: "b", State: "running", StackName: "s"},
	}
	running, stopped := countScheduledStates(containers, nil, []models.Stack{{Name: "s", Enabled: true}})
	if running != 2 || stopped != 0 {
		t.Fatalf("got running=%d stopped=%d, want running=2 stopped=0", running, stopped)
	}
}
