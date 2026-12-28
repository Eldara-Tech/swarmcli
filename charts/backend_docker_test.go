// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package charts

import (
	"context"
	"testing"
	"time"

	"github.com/docker/docker/api/types/swarm"
	"github.com/stretchr/testify/require"

	"github.com/Eldara-Tech/swarmcli/v2/docker"
)

// A named backend addresses the context it was constructed with, not the one
// the process is pointed at. DOCKER_CONTEXT is set to something else here
// precisely so a fallback would be visible.
func TestNamedBackendIgnoresTheAmbientContext(t *testing.T) {
	t.Setenv("DOCKER_CONTEXT", "ambient")

	b, ok := NewDockerBackend("swarm-b").(*dockerBackend)
	require.True(t, ok)

	name, err := b.contextName()
	require.NoError(t, err)
	require.Equal(t, "swarm-b", name)
}

// The default backend keeps resolving the ambient context, so the CLI behaves
// exactly as it did.
func TestAmbientBackendResolvesTheProcessContext(t *testing.T) {
	t.Setenv("DOCKER_CONTEXT", "ambient")

	name, err := (&dockerBackend{}).contextName()
	require.NoError(t, err)
	require.Equal(t, "ambient", name)
}

// A named backend must not write to the shared snapshot cache. The cache holds
// exactly one swarm, so a reconcile against a second one that refreshed it
// would replace another swarm's state with its own — and every reader of the
// cache, including a TUI in the same process, would silently follow.
func TestNamedBackendRefreshDoesNotTouchTheSharedCache(t *testing.T) {
	t.Cleanup(docker.InvalidateSnapshot)
	mine := &docker.SwarmSnapshot{Services: []swarm.Service{{ID: "sentinel"}}}
	docker.SetSnapshot(mine)

	require.NoError(t, NewDockerBackend("swarm-b").RefreshSnapshot(context.Background()))

	got := docker.GetSnapshot()
	require.NotNil(t, got)
	require.Len(t, got.Services, 1)
	require.Equal(t, "sentinel", got.Services[0].ID, "the shared cache must be untouched")
}

// --- ServiceStatesFrom ---

func readyNode(id string) swarm.Node {
	return swarm.Node{
		ID:     id,
		Status: swarm.NodeStatus{State: swarm.NodeStateReady},
		Spec:   swarm.NodeSpec{Availability: swarm.NodeAvailabilityActive},
	}
}

func stackService(id, stack string, replicas uint64) swarm.Service {
	return swarm.Service{
		ID: id,
		Spec: swarm.ServiceSpec{
			Annotations: swarm.Annotations{
				Name:   id,
				Labels: map[string]string{"com.docker.stack.namespace": stack},
			},
			Mode: swarm.ServiceMode{Replicated: &swarm.ReplicatedService{Replicas: &replicas}},
		},
	}
}

// The slot is not decoration: swarm numbers a replicated service's replicas
// from 1, and the convergence count keeps only the newest task in each slot, so
// two tasks sharing slot 0 are two generations of one replica.
func runningTask(svcID, nodeID string, slot int) swarm.Task {
	return swarm.Task{
		ServiceID:    svcID,
		NodeID:       nodeID,
		Slot:         slot,
		DesiredState: swarm.TaskStateRunning,
		Status:       swarm.TaskStatus{State: swarm.TaskStateRunning},
	}
}

// The states a caller gets carry both halves: the display line from the service
// entry, and the convergence facts --wait and a health rollup decide on.
func TestServiceStatesFromCarriesBothHalves(t *testing.T) {
	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{stackService("api", "mystack", 2)},
		Tasks:    []swarm.Task{runningTask("api", "n1", 1), runningTask("api", "n1", 2)},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.Equal(t, "api", states[0].Name)
	require.Equal(t, "replicated", states[0].Mode)
	require.Equal(t, "2/2", states[0].Replicas)
	require.Equal(t, 2, states[0].Running, "the running count is by ACTUAL state, not desired (#480)")
	require.Equal(t, 2, states[0].Desired)
}

// An upgrade that has been accepted but not begun must not read as converged to
// --wait, which polls exactly this.
func TestServiceStatesFromCarriesAnUpdateNotBegun(t *testing.T) {
	old := swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: "app:1"}}
	svc := stackService("web", "mystack", 1)
	svc.Spec.TaskTemplate = swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: "app:2"}}
	svc.PreviousSpec = &swarm.ServiceSpec{TaskTemplate: old}
	task := runningTask("web", "n1", 1)
	task.Spec = old
	snap := &docker.SwarmSnapshot{
		Nodes: []swarm.Node{readyNode("n1")}, Services: []swarm.Service{svc}, Tasks: []swarm.Task{task},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.True(t, states[0].UpdatePending)
	require.Equal(t, PhaseProgressing, Rollup(states).Phase)
}

// A task waiting on its healthcheck reaches the caller as Starting: a sequential
// rollout holds such a service rather than treat it as down.
func TestServiceStatesFromCarriesTasksOnTheirWayUp(t *testing.T) {
	task := runningTask("peer", "n1", 1)
	task.Status.State = swarm.TaskStateStarting
	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{stackService("peer", "mystack", 1)},
		Tasks:    []swarm.Task{task},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.Equal(t, 0, states[0].Running)
	require.Equal(t, 1, states[0].Starting)
}

// The rule this function exists to keep one copy of. A one-shot step ends with
// its task Complete and nothing running, which is its success state — without
// this the release reads 0/1 forever and looks degraded when it is done (#443).
func TestServiceStatesFromReportsAFinishedJobAsCompleted(t *testing.T) {
	svc := stackService("init", "mystack", 1)
	svc.Spec.TaskTemplate.RestartPolicy = &swarm.RestartPolicy{Condition: swarm.RestartPolicyConditionNone}

	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{svc},
		Tasks: []swarm.Task{{
			ServiceID: "init",
			NodeID:    "n1",
			// Old enough to have served out the stability window, which applies
			// to a job's task as much as to a long-running one.
			Meta:         swarm.Meta{CreatedAt: time.Now().Add(-time.Hour)},
			DesiredState: swarm.TaskStateShutdown,
			Status:       swarm.TaskStatus{State: swarm.TaskStateComplete},
		}},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.True(t, states[0].Job)
	require.Zero(t, states[0].Running, "a finished job has nothing running")
	require.Equal(t, 1, states[0].Completed)
	require.Equal(t, "1/1", states[0].Replicas, "a completed task counts toward the target")
	require.Equal(t, "completed", states[0].Status)
	require.Equal(t, PhaseConverged, Rollup(states).Phase, "and the release is converged, not degraded")
}

// A service run on a schedule by its restart delay rests with nothing running
// between runs, which is its success state as much as a finished job's: the
// ratio counts the run that ended, and the release is converged
// (Eldara-Tech/swarmcli-cd#322).
func TestServiceStatesFromReportsARestingServiceAsCompleted(t *testing.T) {
	svc := stackService("renovate", "mystack", 1)
	delay := 4 * time.Hour
	svc.Spec.TaskTemplate.RestartPolicy = &swarm.RestartPolicy{Condition: swarm.RestartPolicyConditionAny, Delay: &delay}
	start := time.Now().Add(-time.Hour)

	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{svc},
		Tasks: []swarm.Task{{
			ID: "run", ServiceID: "renovate", NodeID: "n1", Slot: 1,
			Meta:         swarm.Meta{CreatedAt: start},
			DesiredState: swarm.TaskStateShutdown,
			Status:       swarm.TaskStatus{State: swarm.TaskStateComplete},
		}, {
			ID: "next", ServiceID: "renovate", NodeID: "n1", Slot: 1,
			Meta:         swarm.Meta{CreatedAt: start.Add(10 * time.Minute)},
			DesiredState: swarm.TaskStateReady,
			Status:       swarm.TaskStatus{State: swarm.TaskStateReady},
		}},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.False(t, states[0].Job)
	require.Equal(t, "1/1", states[0].Replicas)
	require.Equal(t, "completed", states[0].Status)
	require.Equal(t, PhaseConverged, Rollup(states).Phase)
}

// The keycloak service in Eldara-Tech/swarmcli-cd#336: its update paused on a
// failed task, a restart then brought the new spec up, and the service read
// wedged although nothing was left on the old one. A second slot the rollout
// never reached keeps the same pause wedged.
func TestServiceStatesFromSettlesAPauseEverySlotHasOutgrown(t *testing.T) {
	svc := stackService("keycloak", "mystack", 1)
	started := time.Now().Add(-24 * time.Hour)
	svc.UpdateStatus = &swarm.UpdateStatus{State: swarm.UpdateStatePaused, StartedAt: &started}
	task := func(slot int, created time.Time, desired, state swarm.TaskState) swarm.Task {
		return swarm.Task{
			ServiceID: "keycloak", NodeID: "n1", Slot: slot,
			Meta:         swarm.Meta{CreatedAt: created},
			DesiredState: desired,
			Status:       swarm.TaskStatus{State: state},
		}
	}
	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{svc},
		Tasks: []swarm.Task{
			task(1, started.Add(-time.Hour), swarm.TaskStateShutdown, swarm.TaskStateShutdown),
			task(1, started.Add(time.Minute), swarm.TaskStateShutdown, swarm.TaskStateFailed),
			task(1, started.Add(2*time.Minute), swarm.TaskStateRunning, swarm.TaskStateRunning),
		},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.Equal(t, "paused", states[0].UpdateState)
	require.Equal(t, 1, states[0].UpToDate)
	require.Equal(t, PhaseConverged, Rollup(states).Phase)

	replicas := uint64(2)
	snap.Services[0].Spec.Mode.Replicated.Replicas = &replicas
	snap.Tasks = append(snap.Tasks, task(2, started.Add(-time.Hour), swarm.TaskStateRunning, swarm.TaskStateRunning))
	states = ServiceStatesFrom(snap, "mystack")
	require.Equal(t, 1, states[0].UpToDate)
	require.Equal(t, PhaseWedged, Rollup(states).Phase)
}

// A native job's ratio is its progress, completions against TotalCompletions,
// and it reads "completed" only once every completion is in (issue #666).
func TestServiceStatesFromReportsNativeJobProgress(t *testing.T) {
	total, maxConc := uint64(3), uint64(1)
	svc := stackService("batch", "mystack", 1)
	svc.Spec.Mode = swarm.ServiceMode{ReplicatedJob: &swarm.ReplicatedJob{MaxConcurrent: &maxConc, TotalCompletions: &total}}
	svc.JobStatus = &swarm.JobStatus{}
	task := func(slot int, state swarm.TaskState) swarm.Task {
		return swarm.Task{
			ServiceID: "batch", NodeID: "n1", Slot: slot,
			Meta:         swarm.Meta{CreatedAt: time.Now().Add(-time.Hour)},
			DesiredState: swarm.TaskStateComplete,
			Status:       swarm.TaskStatus{State: state},
			JobIteration: &swarm.Version{},
		}
	}
	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{svc},
		Tasks:    []swarm.Task{task(0, swarm.TaskStateComplete), task(1, swarm.TaskStateRunning)},
	}

	states := ServiceStatesFrom(snap, "mystack")
	require.Len(t, states, 1)
	require.Equal(t, "replicated job", states[0].Mode)
	require.Equal(t, "1/3", states[0].Replicas)
	require.Equal(t, "active", states[0].Status)
	require.Equal(t, PhaseProgressing, Rollup(states).Phase)

	snap.Tasks = []swarm.Task{task(0, swarm.TaskStateComplete), task(1, swarm.TaskStateComplete), task(2, swarm.TaskStateComplete)}
	states = ServiceStatesFrom(snap, "mystack")
	require.Equal(t, "3/3", states[0].Replicas)
	require.Equal(t, "completed", states[0].Status)
	require.Equal(t, PhaseConverged, Rollup(states).Phase)
}

// A snapshot holding several stacks answers about one of them.
func TestServiceStatesFromIsScopedToTheStack(t *testing.T) {
	snap := &docker.SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{stackService("mine", "a", 1), stackService("theirs", "b", 1)},
		Tasks:    []swarm.Task{runningTask("mine", "n1", 1), runningTask("theirs", "n1", 1)},
	}

	states := ServiceStatesFrom(snap, "a")
	require.Len(t, states, 1)
	require.Equal(t, "mine", states[0].Name)
}
