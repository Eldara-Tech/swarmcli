// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package docker

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/system"
)

// fakeJoinTokenClient satisfies joinTokenClient, serving a manager node with
// ID "self" at 10.0.0.1:2377 unless a test overrides node, and recording what
// it was asked.
type fakeJoinTokenClient struct {
	infoErr, nodeErr, swarmErr, updateErr error
	node                                  *swarm.Node

	inspectedNode string
	updates       int
	updateVersion swarm.Version
	updateSpec    swarm.Spec
	updateFlags   swarm.UpdateFlags
}

var fakeSwarm = swarm.Swarm{
	ClusterInfo: swarm.ClusterInfo{
		Meta: swarm.Meta{Version: swarm.Version{Index: 42}},
		Spec: swarm.Spec{Annotations: swarm.Annotations{Name: "default"}},
	},
	JoinTokens: swarm.JoinTokens{Worker: "SWMTKN-1-worker", Manager: "SWMTKN-1-manager"},
}

func (f *fakeJoinTokenClient) Info(context.Context) (system.Info, error) {
	return system.Info{Swarm: swarm.Info{NodeID: "self"}}, f.infoErr
}

func (f *fakeJoinTokenClient) NodeInspectWithRaw(_ context.Context, nodeID string) (swarm.Node, []byte, error) {
	f.inspectedNode = nodeID
	if f.nodeErr != nil {
		return swarm.Node{}, nil, f.nodeErr
	}
	if f.node != nil {
		return *f.node, nil, nil
	}
	return swarm.Node{ManagerStatus: &swarm.ManagerStatus{Addr: "10.0.0.1:2377"}}, nil, nil
}

func (f *fakeJoinTokenClient) SwarmInspect(context.Context) (swarm.Swarm, error) {
	if f.swarmErr != nil {
		return swarm.Swarm{}, f.swarmErr
	}
	return fakeSwarm, nil
}

func (f *fakeJoinTokenClient) SwarmUpdate(_ context.Context, version swarm.Version, spec swarm.Spec, flags swarm.UpdateFlags) error {
	f.updates++
	f.updateVersion, f.updateSpec, f.updateFlags = version, spec, flags
	return f.updateErr
}

func TestJoinCommand_PerRole(t *testing.T) {
	cases := []struct {
		role swarm.NodeRole
		want string
	}{
		{swarm.NodeRoleWorker, "docker swarm join --token SWMTKN-1-worker 10.0.0.1:2377"},
		{swarm.NodeRoleManager, "docker swarm join --token SWMTKN-1-manager 10.0.0.1:2377"},
	}
	for _, c := range cases {
		t.Run(string(c.role), func(t *testing.T) {
			f := &fakeJoinTokenClient{}
			got, err := joinCommand(context.Background(), f, c.role)
			if err != nil {
				t.Fatalf("joinCommand: %v", err)
			}
			if got != c.want {
				t.Fatalf("joinCommand = %q, want %q", got, c.want)
			}
			if f.inspectedNode != "self" {
				t.Fatalf("inspected node %q, want the connected node %q", f.inspectedNode, "self")
			}
		})
	}
}

func TestJoinCommand_Errors(t *testing.T) {
	daemonErr := errors.New("This node is not a swarm manager.")
	cases := []struct {
		name string
		f    *fakeJoinTokenClient
		want string
	}{
		{"swarm inspect", &fakeJoinTokenClient{swarmErr: daemonErr}, "inspect swarm: "},
		{"info", &fakeJoinTokenClient{infoErr: daemonErr}, "query docker info: "},
		{"node inspect", &fakeJoinTokenClient{nodeErr: daemonErr}, "inspect node: "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := joinCommand(context.Background(), c.f, swarm.NodeRoleWorker)
			if !errors.Is(err, daemonErr) {
				t.Fatalf("err = %v, want it to wrap %v", err, daemonErr)
			}
			if !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err = %q, want prefix %q", err, c.want)
			}
		})
	}
}

func TestJoinCommand_ConnectedNodeNotManager(t *testing.T) {
	f := &fakeJoinTokenClient{node: &swarm.Node{Description: swarm.NodeDescription{Hostname: "w1"}}}
	_, err := joinCommand(context.Background(), f, swarm.NodeRoleWorker)
	if err == nil || err.Error() != "node 'w1' is not a manager" {
		t.Fatalf("err = %v, want node 'w1' is not a manager", err)
	}
}

func TestRotateJoinToken_PerRole(t *testing.T) {
	cases := []struct {
		role swarm.NodeRole
		want swarm.UpdateFlags
	}{
		{swarm.NodeRoleWorker, swarm.UpdateFlags{RotateWorkerToken: true}},
		{swarm.NodeRoleManager, swarm.UpdateFlags{RotateManagerToken: true}},
	}
	for _, c := range cases {
		t.Run(string(c.role), func(t *testing.T) {
			f := &fakeJoinTokenClient{}
			if err := rotateJoinToken(context.Background(), f, c.role); err != nil {
				t.Fatalf("rotateJoinToken: %v", err)
			}
			if f.updates != 1 || f.updateFlags != c.want {
				t.Fatalf("updates = %d with %+v, want 1 with %+v", f.updates, f.updateFlags, c.want)
			}
			// The swarm's own version and spec go back unchanged, so the
			// rotation is all the update does.
			if f.updateVersion != fakeSwarm.Version || f.updateSpec.Name != fakeSwarm.Spec.Name {
				t.Fatalf("update sent version %+v spec %q, want the inspected %+v %q",
					f.updateVersion, f.updateSpec.Name, fakeSwarm.Version, fakeSwarm.Spec.Name)
			}
		})
	}
}

func TestRotateJoinToken_Errors(t *testing.T) {
	daemonErr := errors.New("permission denied")
	cases := []struct {
		name        string
		f           *fakeJoinTokenClient
		want        string
		wantUpdates int
	}{
		{"swarm inspect", &fakeJoinTokenClient{swarmErr: daemonErr}, "inspect swarm: ", 0},
		{"swarm update", &fakeJoinTokenClient{updateErr: daemonErr}, "rotate worker join token: ", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := rotateJoinToken(context.Background(), c.f, swarm.NodeRoleWorker)
			if !errors.Is(err, daemonErr) {
				t.Fatalf("err = %v, want it to wrap %v", err, daemonErr)
			}
			if !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("err = %q, want prefix %q", err, c.want)
			}
			if c.f.updates != c.wantUpdates {
				t.Fatalf("updates = %d, want %d", c.f.updates, c.wantUpdates)
			}
		})
	}
}
