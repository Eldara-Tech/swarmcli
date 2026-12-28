// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package docker

import (
	"testing"

	"github.com/docker/docker/api/types/swarm"
	"github.com/stretchr/testify/require"
)

func globalSvcInStack(id, stack string, constraints ...string) swarm.Service {
	svc := svcInStack(id, stack)
	svc.Spec.Mode = swarm.ServiceMode{Global: &swarm.GlobalService{}}
	if len(constraints) > 0 {
		svc.Spec.TaskTemplate.Placement = &swarm.Placement{Constraints: constraints}
	}
	return svc
}

// --wait must not sit out its timeout on a global service that is already fully
// deployed. Measuring it against the workers it is forbidden to run on made
// every manager-pinned agent look permanently half-rolled-out (issue #643).
func TestStackConvergenceGlobalHonoursPlacementConstraints(t *testing.T) {
	mgr, wrk := readyNode("m1"), readyNode("w1")
	mgr.Spec.Role, wrk.Spec.Role = swarm.NodeRoleManager, swarm.NodeRoleWorker

	snap := &SwarmSnapshot{
		Nodes:    []swarm.Node{mgr, wrk},
		Services: []swarm.Service{globalSvcInStack("agent", "mystack", "node.role == manager")},
		Tasks: []swarm.Task{
			taskInState("agent", "m1", swarm.TaskStateRunning, swarm.TaskStateRunning),
		},
	}

	conv := snap.StackConvergence("mystack")
	require.Len(t, conv, 1)
	require.Equal(t, 1, conv[0].Running)
	require.Equal(t, 1, conv[0].Desired)
}

// Swarm keeps a paused node's tasks running, so both halves of the ratio must
// count it. Dropping the node from the denominator while its task still counted
// in the numerator reported 2/1.
func TestStackConvergenceCountsPausedNodes(t *testing.T) {
	paused := readyNode("n2")
	paused.Spec.Availability = swarm.NodeAvailabilityPause

	snap := &SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1"), paused},
		Services: []swarm.Service{globalSvcInStack("agent", "mystack")},
		Tasks: []swarm.Task{
			taskInState("agent", "n1", swarm.TaskStateRunning, swarm.TaskStateRunning),
			taskInState("agent", "n2", swarm.TaskStateRunning, swarm.TaskStateRunning),
		},
	}

	conv := snap.StackConvergence("mystack")
	require.Len(t, conv, 1)
	require.Equal(t, 2, conv[0].Running)
	require.Equal(t, 2, conv[0].Desired)
}

// A drained node runs nothing and is not waited for.
func TestStackConvergenceSkipsDrainedNodes(t *testing.T) {
	drained := readyNode("n2")
	drained.Spec.Availability = swarm.NodeAvailabilityDrain

	snap := &SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1"), drained},
		Services: []swarm.Service{globalSvcInStack("agent", "mystack")},
		Tasks: []swarm.Task{
			taskInState("agent", "n1", swarm.TaskStateRunning, swarm.TaskStateRunning),
			taskInState("agent", "n2", swarm.TaskStateRunning, swarm.TaskStateRunning),
		},
	}

	conv := snap.StackConvergence("mystack")
	require.Len(t, conv, 1)
	require.Equal(t, 1, conv[0].Running, "a drained node's task is not waited for")
	require.Equal(t, 1, conv[0].Desired)
}

// A task waiting on its healthcheck is Starting, not down, and is not counted as
// running either. A Pending one is neither, even with a node named, as swarm leaves
// a global task on a node that lacks the resources: a sequential rollout treats
// that service as down.
func TestStackConvergenceCountsATaskOnItsWayUp(t *testing.T) {
	snap := &SwarmSnapshot{
		Nodes:    []swarm.Node{readyNode("n1")},
		Services: []swarm.Service{svcInStack("peer", "mystack"), svcInStack("lost", "mystack")},
		Tasks: []swarm.Task{
			taskInState("peer", "n1", swarm.TaskStateRunning, swarm.TaskStateStarting),
			taskInState("lost", "n1", swarm.TaskStateRunning, swarm.TaskStatePending),
		},
	}

	conv := map[string]ServiceConvergence{}
	for _, c := range snap.StackConvergence("mystack") {
		conv[c.Name] = c
	}
	require.Equal(t, 0, conv["peer"].Running)
	require.Equal(t, 1, conv["peer"].Starting)
	require.Equal(t, 0, conv["lost"].Running)
	require.Equal(t, 0, conv["lost"].Starting, "a Pending task is not on its way up")
}

// Eldara-Tech/swarmcli-cd#370: swarm restarts nothing for a change to the
// placement alone while the node still satisfies it, so a rollout has to tell
// that change from one that replaces tasks.
func TestStackConvergenceTellsAChangeToThePlacementAlone(t *testing.T) {
	platforms := &swarm.Placement{Platforms: []swarm.Platform{{Architecture: "arm64", OS: "linux"}}}
	spec := func(image string, placement *swarm.Placement) swarm.TaskSpec {
		return swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: image}, Placement: placement}
	}
	for name, tc := range map[string]struct {
		prev            *swarm.TaskSpec
		now             swarm.TaskSpec
		changed, placed bool
	}{
		"platforms left out":  {ptr(spec("a", platforms)), spec("a", &swarm.Placement{}), true, true},
		"constraint added":    {ptr(spec("a", nil)), spec("a", &swarm.Placement{Constraints: []string{"node.role == manager"}}), true, true},
		"image and placement": {ptr(spec("a", platforms)), spec("b", nil), true, false},
		"image alone":         {ptr(spec("a", platforms)), spec("b", platforms), true, false},
		"nothing":             {ptr(spec("a", platforms)), spec("a", platforms), false, false},
		"never updated":       {nil, spec("a", platforms), false, false},
	} {
		t.Run(name, func(t *testing.T) {
			svc := svcInStack("peer", "mystack")
			svc.Spec.TaskTemplate = tc.now
			if tc.prev != nil {
				svc.PreviousSpec = &swarm.ServiceSpec{TaskTemplate: *tc.prev}
			}
			conv := (&SwarmSnapshot{Services: []swarm.Service{svc}}).StackConvergence("mystack")
			require.Len(t, conv, 1)
			require.Equal(t, tc.changed, conv[0].TaskSpecChanged)
			require.Equal(t, tc.placed, conv[0].PlacementOnly)
		})
	}
}

// Accepting an update clears UpdateStatus, and swarm sets it again only when the
// updater starts. In between, only the running task's own spec tells that it is
// about to be replaced.
func TestStackConvergenceReportsAnUpdateNotBegun(t *testing.T) {
	spec := func(image string, constraints ...string) swarm.TaskSpec {
		return swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: image}, Placement: &swarm.Placement{Constraints: constraints}}
	}
	for name, tc := range map[string]struct {
		prev    *swarm.TaskSpec
		now     swarm.TaskSpec
		task    swarm.TaskSpec
		status  *swarm.UpdateStatus
		pending bool
	}{
		"old task, no status":            {ptr(spec("a")), spec("b"), spec("a"), nil, true},
		"new task, no status":            {ptr(spec("a")), spec("b"), spec("b"), nil, false},
		"the updater has begun":          {ptr(spec("a")), spec("b"), spec("a"), &swarm.UpdateStatus{State: swarm.UpdateStateUpdating}, false},
		"the update changed no template": {ptr(spec("a")), spec("a"), spec("a"), nil, false},
		"the update changed placement":   {ptr(spec("a")), spec("a", "node.role == manager"), spec("a"), nil, false},
		"never updated":                  {nil, spec("a"), spec("a"), nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			svc := svcInStack("web", "mystack")
			svc.Spec.TaskTemplate = tc.now
			svc.Spec.TaskTemplate.Runtime = swarm.RuntimeContainer // as the API returns it, unlike a task's
			svc.UpdateStatus = tc.status
			if tc.prev != nil {
				svc.PreviousSpec = &swarm.ServiceSpec{TaskTemplate: *tc.prev}
				svc.PreviousSpec.TaskTemplate.Runtime = swarm.RuntimeContainer
			}
			task := taskInState("web", "n1", swarm.TaskStateRunning, swarm.TaskStateRunning)
			task.Spec = tc.task
			conv := (&SwarmSnapshot{
				Nodes: []swarm.Node{readyNode("n1")}, Services: []swarm.Service{svc}, Tasks: []swarm.Task{task},
			}).StackConvergence("mystack")
			require.Len(t, conv, 1)
			require.Equal(t, 1, conv[0].Running)
			require.Equal(t, tc.pending, conv[0].UpdatePending)
		})
	}
}

func ptr[T any](v T) *T { return &v }
