// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

//go:build integration

package node

import (
	"context"
	"github.com/Eldara-Tech/swarmcli/v2/docker"
	swarmlog "github.com/Eldara-Tech/swarmcli/v2/utils/log"
	"testing"

	"github.com/docker/docker/api/types/swarm"
	"github.com/stretchr/testify/require"
)

func TestListNodes(t *testing.T) {
	swarmlog.InitTestIfTestLogEnv()

	snap, err := docker.RefreshSnapshot()
	require.NoError(t, err)
	require.NotEmpty(t, snap.Nodes, "swarm should have at least one node")
}

func TestNodeEntries(t *testing.T) {
	swarmlog.InitTestIfTestLogEnv()

	snap, err := docker.RefreshSnapshot()
	require.NoError(t, err)

	entries := snap.ToNodeEntries()
	require.NotEmpty(t, entries)

	for _, e := range entries {
		require.NotEmpty(t, e.Hostname, "each node should have a hostname")
		require.NotEmpty(t, e.Role, "each node should have a role")
		require.NotEmpty(t, e.State, "each node should have a state")
		require.NotEmpty(t, e.Availability, "each node should have availability")
		t.Logf("Node: %s role=%s state=%s avail=%s manager=%v",
			e.Hostname, e.Role, e.State, e.Availability, e.Manager)
	}
}

func TestAddAndRemoveNodeLabel(t *testing.T) {
	swarmlog.InitTestIfTestLogEnv()
	ctx := context.Background()

	snap, err := docker.RefreshSnapshot()
	require.NoError(t, err)
	require.NotEmpty(t, snap.Nodes)

	nodeID := snap.Nodes[0].ID
	labelKey := "swarmcli-test-label"
	labelValue := "test-value"

	// Add label
	err = docker.AddNodeLabel(ctx, nodeID, labelKey, labelValue)
	require.NoError(t, err, "AddNodeLabel should succeed")
	t.Logf("Added label %s=%s to node %s", labelKey, labelValue, nodeID)

	// Verify label exists
	snap2, err := docker.RefreshSnapshot()
	require.NoError(t, err)
	entries := snap2.ToNodeEntries()
	var found bool
	for _, e := range entries {
		if e.ID == nodeID {
			val, ok := e.Labels[labelKey]
			require.True(t, ok, "label should exist on node")
			require.Equal(t, labelValue, val)
			found = true
			break
		}
	}
	require.True(t, found, "node should be found in entries")

	// Remove label
	err = docker.RemoveNodeLabel(ctx, nodeID, labelKey)
	require.NoError(t, err, "RemoveNodeLabel should succeed")

	// Verify label is gone
	snap3, err := docker.RefreshSnapshot()
	require.NoError(t, err)
	for _, n := range snap3.Nodes {
		if n.ID == nodeID {
			_, ok := n.Spec.Labels[labelKey]
			require.False(t, ok, "label should be removed")
			break
		}
	}
}

func TestJoinCommand(t *testing.T) {
	swarmlog.InitTestIfTestLogEnv()
	ctx := context.Background()

	worker, err := docker.JoinCommand(ctx, swarm.NodeRoleWorker)
	require.NoError(t, err)
	manager, err := docker.JoinCommand(ctx, swarm.NodeRoleManager)
	require.NoError(t, err)

	for _, cmd := range []string{worker, manager} {
		require.Regexp(t, `^docker swarm join --token SWMTKN-1-\S+ \S+:2377$`, cmd)
	}
	require.NotEqual(t, worker, manager, "workers and managers join with different tokens")
}

// Rotating the worker token leaves the workers already in the test swarm in
// it, so this is safe to run against the shared environment.
func TestRotateJoinToken(t *testing.T) {
	swarmlog.InitTestIfTestLogEnv()
	ctx := context.Background()

	workerBefore, err := docker.JoinCommand(ctx, swarm.NodeRoleWorker)
	require.NoError(t, err)
	managerBefore, err := docker.JoinCommand(ctx, swarm.NodeRoleManager)
	require.NoError(t, err)

	require.NoError(t, docker.RotateJoinToken(ctx, swarm.NodeRoleWorker))

	workerAfter, err := docker.JoinCommand(ctx, swarm.NodeRoleWorker)
	require.NoError(t, err)
	managerAfter, err := docker.JoinCommand(ctx, swarm.NodeRoleManager)
	require.NoError(t, err)
	require.NotEqual(t, workerBefore, workerAfter, "the worker token should change")
	require.Equal(t, managerBefore, managerAfter, "the manager token should not")
}
