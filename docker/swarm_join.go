// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package docker

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/system"
)

// joinTokenClient is the subset of the Docker client used to read and rotate
// join tokens. *client.Client satisfies it; it exists so joinCommand and
// rotateJoinToken are unit-testable without a live daemon.
type joinTokenClient interface {
	Info(ctx context.Context) (system.Info, error)
	NodeInspectWithRaw(ctx context.Context, nodeID string) (swarm.Node, []byte, error)
	SwarmInspect(ctx context.Context) (swarm.Swarm, error)
	SwarmUpdate(ctx context.Context, version swarm.Version, spec swarm.Spec, flags swarm.UpdateFlags) error
}

// JoinCommand returns the command a host runs to join the swarm as role, as
// `docker swarm join-token <role>` prints it: the role's token and the address
// of the manager the active Docker client is connected to.
func JoinCommand(ctx context.Context, role swarm.NodeRole) (string, error) {
	c, err := GetClient()
	if err != nil {
		return "", err
	}
	return joinCommand(ctx, c, role)
}

func joinCommand(ctx context.Context, c joinTokenClient, role swarm.NodeRole) (string, error) {
	sw, err := c.SwarmInspect(ctx)
	if err != nil {
		return "", fmt.Errorf("inspect swarm: %w", err)
	}
	info, err := c.Info(ctx)
	if err != nil {
		return "", fmt.Errorf("query docker info: %w", err)
	}
	node, _, err := c.NodeInspectWithRaw(ctx, info.Swarm.NodeID)
	if err != nil {
		return "", fmt.Errorf("inspect node: %w", err)
	}
	if node.ManagerStatus == nil {
		return "", fmt.Errorf("node '%s' is not a manager", node.Description.Hostname)
	}

	token := sw.JoinTokens.Worker
	if role == swarm.NodeRoleManager {
		token = sw.JoinTokens.Manager
	}
	return fmt.Sprintf("docker swarm join --token %s %s", token, node.ManagerStatus.Addr), nil
}

// RotateJoinToken replaces role's join token, as `docker swarm join-token
// --rotate <role>` does. Hosts can no longer join with the old token; nodes
// already in the swarm are unaffected.
func RotateJoinToken(ctx context.Context, role swarm.NodeRole) error {
	c, err := GetClient()
	if err != nil {
		return err
	}
	return rotateJoinToken(ctx, c, role)
}

func rotateJoinToken(ctx context.Context, c joinTokenClient, role swarm.NodeRole) error {
	sw, err := c.SwarmInspect(ctx)
	if err != nil {
		return fmt.Errorf("inspect swarm: %w", err)
	}
	if err := c.SwarmUpdate(ctx, sw.Version, sw.Spec, swarm.UpdateFlags{
		RotateWorkerToken:  role == swarm.NodeRoleWorker,
		RotateManagerToken: role == swarm.NodeRoleManager,
	}); err != nil {
		return fmt.Errorf("rotate %s join token: %w", role, err)
	}
	return nil
}
