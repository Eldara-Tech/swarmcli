// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package charts

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// RolloutLabel, set to RolloutSequential as a deploy label, marks a service that
// must not be updated together with the others marked the same way. On an
// upgrade, rollback or apply of a release whose marked services are up, swarmcli
// deploys everything else first, then each marked service on its own, in name
// order, waiting for it to converge before the next.
//
// `docker stack deploy` updates every changed service at once. For a clustered
// database that runs one service per peer, as the mariadb-galera chart does,
// that stops every peer together, a full outage the cluster may not recover
// from by itself.
//
// It is a label in the manifest rather than a Chart.yaml field so that a
// revision carries it: a rollback replays the stored manifest and rolls out the
// same way. A swarmcli that predates it sees an ordinary label and deploys
// everything at once, as it always has.
const (
	RolloutLabel      = "com.swarmcli.rollout"
	RolloutSequential = "sequential"
)

// OmittedServicesPreserver is the optional interface a Backend implements when a
// DeployStack whose manifest leaves a service out leaves that service running as
// it is, as `docker stack deploy` without --prune does. A sequential rollout
// deploys such partial manifests, so it is attempted only against a backend that
// says so; any other gets the whole manifest in one deploy, as before. Optional
// so that adding it breaks no Backend implemented outside this module.
type OmittedServicesPreserver interface {
	PreservesOmittedServices() bool
}

// heldForRollout returns the marked services that are up, running every replica
// they want, by manifest key and in rollout order: the ones this deploy must not
// update together. It is empty on an install, where nothing runs yet and every
// service starts at once as before, and for a backend that cannot deploy a
// partial manifest.
//
// A marked service that is down has no availability to protect, so it goes out
// with the first deploy. Holding it back could deadlock a recovery: after a full
// stop of the mariadb-galera chart every peer waits for the cluster, and the
// upgrade that forces one peer to bootstrap also changes peer 1, which would be
// rolled first and wait forever for the peer it holds back.
//
// A marked service still coming up, its tasks taken by a node but not running yet
// (swarm keeps a task Starting until its healthcheck passes), is held as well while
// another marked service is up. Sent out with the first deploy, it would restart
// together with the first held service, which follows without waiting for it. With
// none up, as after that full stop, where every peer is Starting, none is held.
func (e *Engine) heldForRollout(ctx context.Context, rel *Release) ([]string, error) {
	if p, ok := e.Backend.(OmittedServicesPreserver); !ok || !p.PreservesOmittedServices() {
		return nil, nil
	}
	marked, err := sequentialServices(rel.Manifest)
	if err != nil || len(marked) == 0 {
		return nil, err
	}
	_ = e.Backend.RefreshSnapshot(ctx)
	up, starting := map[string]bool{}, map[string]bool{}
	for _, s := range e.Backend.StackServices(ctx, rel.Name) {
		switch {
		case s.Desired > 0 && s.Running >= s.Desired:
			up[s.Name] = true
		case s.Desired > 0 && s.Running+s.Starting >= s.Desired:
			starting[s.Name] = true
		}
	}
	anyUp := false
	for _, key := range marked {
		anyUp = anyUp || up[rel.Name+"_"+key]
	}
	var held []string
	for _, key := range marked {
		if name := rel.Name + "_" + key; up[name] || (anyUp && starting[name]) {
			held = append(held, key)
		}
	}
	return held, nil
}

// rollOneAtATime deploys each held service on its own, each deploy carrying that
// service and no other, and waits for it before the next. The first deploy,
// without any of them, has already happened.
//
// No other, because `docker stack deploy` updates every service it is handed,
// changed or not, and re-sending one an earlier deploy updated goes wrong two
// ways. Swarm bumps a service's version again when it records an update complete,
// once the monitor window after its last task closes (5s by default), so a deploy
// that read the version before that is refused: "update out of sequence" (#728).
// And a re-sent service that did not change has its PreviousSpec overwritten with
// its current spec, so it reads as an update that changed nothing. What a deploy
// leaves out stays as it is, since it never prunes (stackDeployArgs).
//
// It waits whether or not --wait was asked for: one at a time is the point, and
// without a wait between them the deploys would overlap just as before.
func (e *Engine) rollOneAtATime(ctx context.Context, rel *Release, opts InstallOptions, held []string) error {
	for i, key := range held {
		manifest, _, err := withoutServices(rel.Manifest, func(k string) bool { return k != key })
		if err != nil {
			return err
		}
		name := rel.Name + "_" + key
		before, _ := e.serviceState(ctx, rel.Name, name)
		if err := e.Backend.DeployStack(ctx, DeployRequest{
			Name: rel.Name, Manifest: manifest, Resolve: opts.ResolveImage, Files: rel.Files,
		}); err != nil {
			return fmt.Errorf("deploying service '%s' on its own: %w", name, err)
		}
		_ = e.Backend.RefreshSnapshot(ctx)
		if err := e.waitRolled(ctx, rel.Name, name, before.UpdateStartedAt, opts.Timeout); err != nil {
			return withPending(err, rel.Name, held[i+1:])
		}
	}
	return nil
}

// RolloutError is a sequential rollout that stopped at one service: it
// stalled, or the wait for it ran out. The release's revision is recorded by
// then, so Pending — the marked services after it, which were not updated — is
// what an operator, or a controller resuming the rollout, needs to know.
//
// Its text is what these errors always read as; the fields are for a caller
// that wants to say more than the sentence does (Eldara-Tech/swarmcli-cd#357).
type RolloutError struct {
	// Service is the swarm name of the service the rollout stopped at.
	Service string
	// Pending are the swarm names of the marked services after it, in rollout
	// order. Empty when it was the last.
	Pending []string
	// TimedOut is a wait that ran out; otherwise the service stalled, and
	// Reason says how.
	TimedOut bool
	Reason   string
	// Timeout is the per-service wait in force, the default when none was set.
	Timeout time.Duration
}

func (e *RolloutError) Error() string {
	if e.TimedOut {
		return fmt.Sprintf("timed out waiting for service '%s' to roll out; the services after it were not updated", e.Service)
	}
	return fmt.Sprintf("service '%s': %s; the services after it were not updated", e.Service, e.Reason)
}

// withPending adds the services after the stopped one to a RolloutError, by
// swarm name. Any other error — a cancelled context — passes through.
func withPending(err error, release string, keys []string) error {
	var re *RolloutError
	if !errors.As(err, &re) {
		return err
	}
	for _, key := range keys {
		re.Pending = append(re.Pending, release+"_"+key)
	}
	return re
}

// waitRolled waits for one service's update to finish converging.
//
// An update that left the service's task template as it was restarts nothing,
// so there is nothing to wait for. Otherwise only a state from an update that
// started after `before` counts, in either direction: right after the deploy,
// swarm may not have begun the update yet, so the service still reads as the
// previous generation, converged, or as the paused rollout a previous deploy
// left behind. Both are answers about an update this one replaces.
//
// A change to the placement alone is the exception. Swarm replaces a task for
// it only when the task's node no longer satisfies the constraints, and
// otherwise starts no update at all. The usual case is the platforms an
// image-resolving deploy filled in and the next deploy left out
// (Eldara-Tech/swarmcli-cd#370). So while no update has started, a converged
// service that stays converged for its monitor window has nothing coming. That
// window is how long the Docker CLI's own `service update` watches.
//
// The timeout is per service, on top of the service's own monitor window, which
// the convergence check sits out after the new task starts.
func (e *Engine) waitRolled(ctx context.Context, release, name string, before time.Time, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	deadline := e.now().Add(timeout)
	extended := false
	var quietSince time.Time
	for {
		if st, ok := e.serviceState(ctx, release, name); ok {
			if !st.TaskSpecChanged {
				return nil
			}
			if !extended {
				deadline = deadline.Add(st.Monitor)
				extended = true
			}
			if st.UpdateStartedAt.After(before) {
				switch c := st.Convergence(); c.Phase {
				case PhaseWedged:
					return &RolloutError{Service: name, Reason: c.Reason, Timeout: timeout}
				case PhaseConverged:
					return nil
				}
			} else if st.PlacementOnly && st.Convergence().Phase == PhaseConverged {
				now := e.now()
				if quietSince.IsZero() {
					quietSince = now
				}
				if now.Sub(quietSince) >= max(st.Monitor, defaultStabilityWindow) {
					return nil
				}
			} else {
				quietSince = time.Time{}
			}
		}
		if !e.now().Before(deadline) {
			return &RolloutError{Service: name, TimedOut: true, Timeout: timeout}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(waitPollInterval):
		}
	}
}

// serviceState is one service of a release, by its swarm name.
func (e *Engine) serviceState(ctx context.Context, release, name string) (ServiceState, bool) {
	for _, s := range e.Backend.StackServices(ctx, release) {
		if s.Name == name {
			return s, true
		}
	}
	return ServiceState{}, false
}

// manifestServices returns the parsed manifest and its services mapping, nil
// when it has none.
func manifestServices(manifest string) (*yaml.Node, *yaml.Node, error) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(manifest), &root); err != nil {
		return nil, nil, fmt.Errorf("parse manifest: %w", err)
	}
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return &root, nil, nil
	}
	return &root, mappingValue(root.Content[0], "services"), nil
}

// mappingValue is the value under key in a mapping node, nil when absent or when
// n is not a mapping.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// sequentialServices returns the keys of the services whose deploy labels set
// RolloutLabel to RolloutSequential, sorted. Compose writes labels either as a
// mapping or as a list of key=value strings; both count.
func sequentialServices(manifest string) ([]string, error) {
	_, services, err := manifestServices(manifest)
	if err != nil || services == nil || services.Kind != yaml.MappingNode {
		return nil, err
	}
	var out []string
	for i := 0; i+1 < len(services.Content); i += 2 {
		labels := mappingValue(mappingValue(services.Content[i+1], "deploy"), "labels")
		if labels == nil {
			continue
		}
		marked := false
		switch labels.Kind {
		case yaml.MappingNode:
			marked = mappingValue(labels, RolloutLabel) != nil && mappingValue(labels, RolloutLabel).Value == RolloutSequential
		case yaml.SequenceNode:
			for _, item := range labels.Content {
				if k, v, ok := strings.Cut(item.Value, "="); ok && k == RolloutLabel && v == RolloutSequential {
					marked = true
				}
			}
		}
		if marked {
			out = append(out, services.Content[i].Value)
		}
	}
	sort.Strings(out)
	return out, nil
}

// withoutServices returns the manifest with the services drop names left out and
// everything else, networks, volumes, configs and secrets included, as it was,
// and how many services it still has.
//
// Aliases are expanded first: one whose anchor sits in a service left out would
// otherwise name an anchor the result no longer has, which no YAML parser reads.
func withoutServices(manifest string, drop func(key string) bool) (string, int, error) {
	root, services, err := manifestServices(manifest)
	if err != nil {
		return "", 0, err
	}
	if services == nil || services.Kind != yaml.MappingNode {
		return manifest, 0, nil
	}
	expandAliases(root)
	kept := make([]*yaml.Node, 0, len(services.Content))
	for i := 0; i+1 < len(services.Content); i += 2 {
		if !drop(services.Content[i].Value) {
			kept = append(kept, services.Content[i], services.Content[i+1])
		}
	}
	services.Content = kept
	out, err := yaml.Marshal(root)
	if err != nil {
		return "", 0, fmt.Errorf("write manifest: %w", err)
	}
	return string(out), len(kept) / 2, nil
}

// expandAliases replaces every alias under n with a copy of the node it names, so
// the document means the same once the node carrying the anchor is gone.
func expandAliases(n *yaml.Node) {
	for i, c := range n.Content {
		if c.Kind == yaml.AliasNode && c.Alias != nil {
			c = copyNode(c.Alias)
			n.Content[i] = c
		}
		expandAliases(c)
	}
}

// copyNode is a deep copy of n without its anchor, which stays with the original.
func copyNode(n *yaml.Node) *yaml.Node {
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, k := range n.Content {
		c.Content[i] = copyNode(k)
	}
	return &c
}
