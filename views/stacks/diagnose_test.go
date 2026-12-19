// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package stacksview

import (
	"testing"
	"time"

	"github.com/Eldara-Tech/swarmcli/v2/docker"
	"github.com/Eldara-Tech/swarmcli/v2/views/view"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/docker/docker/api/types/swarm"
	"github.com/stretchr/testify/require"
)

// diagnoseSnapshot builds one node and, per service, its stack, its replica
// target and its tasks' states. A failed task carries an error and is newer
// than anything else, so its service is failing.
func diagnoseSnapshot(services ...diagnoseService) *docker.SwarmSnapshot {
	snap := &docker.SwarmSnapshot{
		Nodes: []swarm.Node{{ID: "n1", Status: swarm.NodeStatus{State: swarm.NodeStateReady}}},
	}
	for _, s := range services {
		replicas := uint64(s.replicas)
		labels := map[string]string{}
		if s.stack != "" {
			labels["com.docker.stack.namespace"] = s.stack
		}
		snap.Services = append(snap.Services, swarm.Service{ID: s.name, Spec: swarm.ServiceSpec{
			Annotations: swarm.Annotations{Name: s.name, Labels: labels},
			Mode:        swarm.ServiceMode{Replicated: &swarm.ReplicatedService{Replicas: &replicas}},
		}})
		for i, state := range s.tasks {
			task := swarm.Task{ServiceID: s.name, Slot: i + 1, NodeID: "n1", DesiredState: swarm.TaskStateRunning,
				Status: swarm.TaskStatus{State: state}}
			if state == swarm.TaskStateFailed {
				task.Meta = swarm.Meta{CreatedAt: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
				task.Status.Err = "task: non-zero exit (1)"
			}
			snap.Tasks = append(snap.Tasks, task)
		}
	}
	return snap
}

type diagnoseService struct {
	stack, name string
	replicas    int
	tasks       []swarm.TaskState
}

// recordDiagnose registers a stand-in ai-diagnose action and returns the ref it
// was last called with.
func recordDiagnose(t *testing.T) *string {
	t.Helper()
	got := new(string)
	view.RegisterAction("ai-diagnose", func(ref string) tea.Cmd {
		return func() tea.Msg { *got = ref; return nil }
	})
	t.Cleanup(func() { view.UnregisterActionForTest("ai-diagnose") })
	return got
}

func TestKey_A_DiagnosesTheFailingService(t *testing.T) {
	got := recordDiagnose(t)
	snap := diagnoseSnapshot(
		diagnoseService{"web", "web_a", 2, []swarm.TaskState{swarm.TaskStateRunning, swarm.TaskStateStarting}},
		diagnoseService{"web", "web_b", 1, []swarm.TaskState{swarm.TaskStateFailed}},
	)
	m := stacksModelWithSnapshot(snap)
	loadStacks(m, snap.ToStackEntries())

	runCmd(m.Update(key("a")))
	require.Equal(t, []string{"web_b", ""}, view.DecodeRef(*got), "a failing service beats a converging one")
}

func TestKey_A_FallsBackToTheFirstConvergingService(t *testing.T) {
	got := recordDiagnose(t)
	snap := diagnoseSnapshot(
		diagnoseService{"web", "web_b", 2, []swarm.TaskState{swarm.TaskStateRunning, swarm.TaskStateStarting}},
		diagnoseService{"web", "web_a", 2, []swarm.TaskState{swarm.TaskStateRunning, swarm.TaskStateStarting}},
	)
	m := stacksModelWithSnapshot(snap)
	loadStacks(m, snap.ToStackEntries())

	runCmd(m.Update(key("a")))
	require.Equal(t, []string{"web_a", ""}, view.DecodeRef(*got))
}

func TestKey_A_ServicesWithoutAStack(t *testing.T) {
	got := recordDiagnose(t)
	snap := diagnoseSnapshot(diagnoseService{"", "loose", 1, []swarm.TaskState{swarm.TaskStateFailed}})
	m := stacksModelWithSnapshot(snap)
	loadStacks(m, snap.ToStackEntries())

	runCmd(m.Update(key("a")))
	require.Equal(t, []string{"loose", ""}, view.DecodeRef(*got))
}

func TestKey_A_HealthyStackSaysSoAndSendsNothing(t *testing.T) {
	got := recordDiagnose(t)
	snap := diagnoseSnapshot(diagnoseService{"web", "web_a", 1, []swarm.TaskState{swarm.TaskStateRunning}})
	m := stacksModelWithSnapshot(snap)
	loadStacks(m, snap.ToStackEntries())

	require.Nil(t, m.Update(key("a")))
	require.Empty(t, *got)
	require.Contains(t, m.toastMessage, `Nothing in stack "web" is failing or converging`)
}

func TestKey_A_HighlightedTaskLeads(t *testing.T) {
	got := recordDiagnose(t)
	snap := diagnoseSnapshot(diagnoseService{"web", "web_a", 1, []swarm.TaskState{swarm.TaskStateRunning}})
	m := stacksModelWithSnapshot(snap)
	loadStacks(m, snap.ToStackEntries())
	m.expandedStacks["web"] = true
	m.stackTasks["web"] = []docker.TaskEntry{{ID: "task-1", ServiceName: "web_a"}, {ID: "task-2", ServiceName: "web_c"}}
	m.selectedTaskIndex = 1

	runCmd(m.Update(key("a")))
	require.Equal(t, []string{"web_c", "task-2"}, view.DecodeRef(*got), "even in a healthy stack")
}

func TestKey_A_NoAction_ShowsBEDialog(t *testing.T) {
	m := testModel()
	loadStacks(m, fakeStacks("web"))

	m.Update(key("a"))
	require.True(t, m.confirmDialog.Visible)
	require.True(t, m.confirmDialog.ErrorMode)
	require.Contains(t, m.confirmDialog.Message, "Diagnose")
	require.Contains(t, m.confirmDialog.Message, "swarmcli.io/be")
}

func TestKey_A_NoSelection_NoOp(t *testing.T) {
	got := recordDiagnose(t)
	m := testModel() // empty list
	require.Nil(t, m.Update(key("a")))
	require.Empty(t, *got)
	require.False(t, m.confirmDialog.Visible)
}

func TestHelp_ListsDiagnose(t *testing.T) {
	m := testModel()
	found := false
	for _, item := range m.ShortHelpItems() {
		if item.Key == "a" {
			found = true
			require.Contains(t, item.Desc, "(BE)")
			require.True(t, item.Disabled)
		}
	}
	require.True(t, found)

	found = false
	for _, item := range GetStacksHelpContent()[0].Items {
		found = found || item.Keys == "<a>"
	}
	require.True(t, found)
}
