// SPDX-License-Identifier: Apache-2.0
// Copyright © 2026 Eldara Tech

package docker

import (
	"reflect"
	"time"

	"github.com/docker/docker/api/types/swarm"
)

// ServiceConvergence is what a caller needs to decide whether one service has
// finished rolling out. It is deliberately separate from ServiceEntry: that
// struct backs the services view, where ReplicasOnNode mirrors `docker service
// ls` and so keeps counting a superseded task while its container runs. Running
// here drops the outgoing generation, which is the question --wait asks and the
// services view answers with UpToDate instead (see issue #480).
type ServiceConvergence struct {
	ID   string
	Name string
	Mode string
	// Running counts tasks that are actually running, on an active node.
	Running int
	// Starting counts tasks on their way to running, on an active node: assigned
	// through starting. A task with a healthcheck stays Starting until its first
	// probe passes, so a service that has just restarted reads Running 0 and
	// Starting 1, not down. A Pending task is not counted, even with a node named.
	Starting int
	// UpToDate counts the tasks in Running that belong to the current
	// generation: during an update, those created after it started, because
	// swarm replaces a slot's task, restarts included, from the spec it now
	// holds. Like Running it counts active nodes only: a global service keeps
	// its task on a down node, and counting that one would let a paused rollout
	// read finished while an active node still runs the old spec.
	UpToDate int
	// Desired is the target count over active nodes.
	Desired int
	// Completed counts tasks that ran to completion on an active node, or for a
	// replicated one-shot on any node: swarm never moves a finished task, so
	// draining or losing its node afterwards does not undo the run. For a
	// service that is not a Job a completed task is one swarm is about to
	// replace, so it counts only while swarm holds that replacement out a
	// restart delay longer than the stability window: a service run on a
	// schedule that way rests at no running task between runs
	// (Eldara-Tech/swarmcli-cd#322).
	Completed int
	// Job reports a service swarm will not restart after a clean exit — a
	// restart policy of "none" or "on-failure". Such a service is *supposed* to
	// end with no task running, so Running < Desired is its success state, not
	// a failure to converge (issue #443).
	//
	// A task that exits non-zero and exhausts its restart budget ends Failed,
	// never Complete, so counting only completed tasks keeps the distinction
	// that matters: finished versus broken.
	Job bool
	// NativeJob reports swarm's own job modes, replicated-job and global-job.
	// Their target is a number of completions, so a running task is progress
	// towards it rather than arrival, and Completed counts only the current
	// run (JobIteration) of the job (issue #666).
	NativeJob bool
	// UpdateState is the raw swarm UpdateStatus.State, empty when there is none:
	// the service has never been updated, or swarm has accepted an update and not
	// begun it (see UpdatePending). It never means "the rollout finished".
	UpdateState string
	// UpdatePending reports an update swarm has accepted but not begun. Accepting
	// one clears UpdateStatus, and the updater sets it again only when it starts,
	// so for that moment the outgoing tasks are all there is to see and nothing
	// says that they are about to be replaced.
	UpdatePending bool
	// Monitor is UpdateConfig.Monitor: the window after a task is created during
	// which its failure still counts against the rollout. Zero when unset.
	Monitor time.Duration
	// NewestTaskAge is how long the newest running task has been alive, measured
	// from task creation — the same instant swarm measures Monitor from.
	//
	// A caller waiting out the monitor window needs it: a task only reports
	// running once its healthcheck passes, so by then start_period and the
	// checks that followed have already consumed part of the window, and
	// sometimes all of it. Zero when nothing is running.
	NewestTaskAge time.Duration
	// DeadTask reports a one-shot whose current task ended without completing
	// and that swarm will not try again: a restart condition of "none" leaves
	// the slot exactly as it is. Nothing about such a release will ever change,
	// so waiting on it only delays the report.
	//
	// Restricted to condition "none" on purpose. Under "on-failure" swarm
	// replaces the task — which is what makes a rejected task survivable there —
	// so a failure is not yet terminal and this stays false.
	DeadTask bool
	// DeadTaskReason is what swarm said about that task: the container's exit
	// status, or why a node would not run it at all ("invalid pool request: Pool
	// overlaps with other one on this address space"). Empty when swarm recorded
	// no message.
	DeadTaskReason string
	// TaskSpecChanged reports that the service's last update changed what its
	// tasks run: Spec.TaskTemplate differs from PreviousSpec's. An update that
	// left it equal, which `docker stack deploy` sends for every service it was
	// handed, restarts nothing, so there is no rollout to wait for.
	TaskSpecChanged bool
	// PlacementOnly reports that the change TaskSpecChanged saw is to the
	// Placement alone. Swarm replaces a task for that only when its node no
	// longer satisfies the constraints, so the update usually restarts nothing
	// and starts no rollout. The common case is the Platforms an image-resolving
	// deploy filled in and a later deploy left out (Eldara-Tech/swarmcli-cd#370).
	PlacementOnly bool
	// UpdateStartedAt is when swarm started the service's most recent update,
	// zero if it never ran one. It is the manager's own timestamp, so comparing
	// two readings of it shows that a new update began without trusting this
	// host's clock against the manager's.
	UpdateStartedAt time.Time
}

// schedulableNodes returns the nodes that can currently run tasks. A task pinned
// to a node that is down never converges, so counting it in the denominator
// would make a release hang until timeout for a reason no redeploy can fix.
//
// The predicate is swarmkit's own (orchestrator/global.updateNode): drained and
// down, nothing else. A stricter one that also demanded Ready and Active split
// the two halves of the ratio apart — a paused node's running task was counted
// in the numerator while the node itself was dropped from the denominator, so a
// healthy global service read 3/2.
func schedulableNodes(snap *SwarmSnapshot) []swarm.Node {
	out := make([]swarm.Node, 0, len(snap.Nodes))
	for _, n := range snap.Nodes {
		if n.Spec.Availability == swarm.NodeAvailabilityDrain || n.Status.State == swarm.NodeStateDown {
			continue
		}
		out = append(out, n)
	}
	return out
}

// nodeIDSet indexes nodes by ID, for callers filtering tasks by node.
func nodeIDSet(nodes []swarm.Node) map[string]struct{} {
	ids := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		ids[n.ID] = struct{}{}
	}
	return ids
}

// LoadStackConvergence returns per-service convergence facts for a stack.
//
// Running counts tasks whose ACTUAL state is running — not their desired state.
// Up-to-dateness comes free: on a rolling update Swarm marks superseded tasks
// DesiredState=shutdown, so requiring both DesiredState and Status.State to be
// running counts exactly the current generation.
func LoadStackConvergence(stackName string) []ServiceConvergence {
	snap, err := GetOrRefreshSnapshot()
	if err != nil {
		l().Warnf("failed to get snapshot: %v", err)
		return nil
	}
	return snap.StackConvergence(stackName)
}

// StackConvergence is LoadStackConvergence against an already-fetched snapshot,
// so a caller polling one specific swarm for convergence does not read another
// swarm's tasks out of the process-wide cache.
func (snap *SwarmSnapshot) StackConvergence(stackName string) []ServiceConvergence {
	return snap.convergence(func(svc swarm.Service) bool {
		return svc.Spec.Labels["com.docker.stack.namespace"] == stackName
	})
}

// ServicesConvergence is StackConvergence for every service in the swarm,
// stacked or not: the swarm-wide health verdict judges them all by one rule.
func (snap *SwarmSnapshot) ServicesConvergence() []ServiceConvergence {
	return snap.convergence(func(swarm.Service) bool { return true })
}

func (snap *SwarmSnapshot) convergence(keep func(swarm.Service) bool) []ServiceConvergence {
	schedulable := schedulableNodes(snap)
	active := nodeIDSet(schedulable)

	var out []ServiceConvergence
	for _, svc := range snap.Services {
		if !keep(svc) {
			continue
		}

		job := isJobService(svc)
		native := isNativeJob(svc)
		// A global service's target is one task per active node, so a task on
		// any other node is outside it, finished or not.
		perNode := svc.Spec.Mode.Global != nil || svc.Spec.Mode.GlobalJob != nil

		running, starting, upToDate, completed, dead := 0, 0, 0, 0, 0
		specChanged, placed := taskSpecChanged(svc), placementOnly(svc)
		pending := false
		since := rolloutStart(svc)
		deadReason := ""
		// Only a restart condition of "none" makes a failed task terminal;
		// "on-failure" is a job too, but swarm replaces the task.
		terminal := job && neverRestarts(svc)
		// Only a restart delay longer than the stability window is a rest between
		// runs: that is a schedule (renovate's interval mode: any, 4h), while
		// swarm's default 5s is the pause a crash loop takes, and a server exiting
		// 0 in one must keep reading as not up. How long the run lasted would be
		// the better test, but swarm records no task's start.
		rests := !job && restartDelay(svc) > max(monitorWindow(svc), DefaultMonitor)
		var newest time.Time
		// Only the newest task in each slot is judged. Swarm keeps terminal
		// tasks in the list up to --task-history-limit, so a one-shot that has
		// run before still lists every earlier Complete task, and counting those
		// let three old successes meet a target of one: a migration whose latest
		// run exited non-zero read converged, and the release detail said "5/1
		// tasks running". An unassigned task has no slot to be the newest of and
		// is dropped here rather than by the NodeID guard this replaces.
		for _, t := range newestTaskPerSlot(svc.ID, snap.Tasks) {
			resting := false
			if rests {
				t, resting = restingRun(t, snap.Tasks)
			}
			// A replicated one-shot's finished task is a fact about its slot,
			// not its node: swarm never reschedules it, so once that node is
			// drained or down, skipping the task would leave the run "0/1"
			// forever.
			finished := job && !perNode && (t.Status.State == swarm.TaskStateComplete ||
				(terminal && isDeadTaskState(t.Status.State)))
			if _, ok := active[t.NodeID]; !ok && !finished {
				continue
			}
			// A job's earlier runs stay in the task list, and a rerun reuses
			// their slots, so a slot not yet reached this run would otherwise
			// still offer last run's Complete task. swarmkit's own count
			// (ListServiceStatuses) filters the same way.
			if native && !inCurrentJobIteration(svc, t) {
				continue
			}
			switch {
			// A native job's tasks carry DesiredState=complete from creation,
			// including while they run.
			case (t.DesiredState == swarm.TaskStateRunning || (native && t.DesiredState == swarm.TaskStateComplete)) &&
				t.Status.State == swarm.TaskStateRunning:
				running++
				if t.CreatedAt.After(since) {
					upToDate++
				}
				// Judged by the task's own spec, not by UpdateStatus being empty: it
				// also stays empty when a slot had no running task to update, and
				// the task swarm then creates already runs the new spec. A change to
				// the placement alone usually replaces nothing, so it is not waited for.
				if svc.UpdateStatus == nil && specChanged && !placed && runsPreviousSpec(t, svc) {
					pending = true
				}
			case t.DesiredState == swarm.TaskStateRunning && comingUp(t.Status.State):
				// Not running yet, so not part of the window below either.
				starting++
				continue
			case resting || (job && t.Status.State == swarm.TaskStateComplete):
				// Swarm sets DesiredState=shutdown once a job's task exits, so
				// this is not reachable through the running arm above. A resting
				// slot arrives here as the run that ended it.
				completed++
			case terminal && isDeadTaskState(t.Status.State):
				// A one-shot swarm will not retry, whose task did not complete:
				// it exited non-zero, or a node refused it outright. The slot
				// keeps this task forever, so the release is as finished as it
				// is ever going to get (issue #651).
				dead++
				if deadReason == "" {
					deadReason = t.Status.Err
				}
			default:
				continue
			}
			// The window is outstanding until the LAST task created has survived
			// it, so the newest task governs. A completed job task counts here
			// too, or --wait would measure the window from zero and sit out a
			// full monitor after the job had already finished.
			if t.CreatedAt.After(newest) {
				newest = t.CreatedAt
			}
		}

		out = append(out, ServiceConvergence{
			ID:              svc.ID,
			Name:            svc.Spec.Name,
			Mode:            getServiceMode(svc),
			Running:         running,
			Starting:        starting,
			UpToDate:        upToDate,
			Completed:       completed,
			Job:             job,
			NativeJob:       native,
			Desired:         desiredOverNodes(svc, schedulable),
			UpdateState:     updateState(svc),
			UpdatePending:   pending,
			Monitor:         monitorWindow(svc),
			NewestTaskAge:   ageSince(newest),
			DeadTask:        dead > 0,
			DeadTaskReason:  deadReason,
			TaskSpecChanged: specChanged,
			PlacementOnly:   placed,
			UpdateStartedAt: updateStartedAt(svc),
		})
	}
	return out
}

// comingUp reports the task states between a node taking a task and the task
// running.
func comingUp(s swarm.TaskState) bool {
	switch s {
	case swarm.TaskStateAssigned, swarm.TaskStateAccepted, swarm.TaskStatePreparing,
		swarm.TaskStateReady, swarm.TaskStateStarting:
		return true
	}
	return false
}

// ageSince is how long ago t was, clamped at zero. CreatedAt comes off the
// manager's clock and is compared against this host's, so skew can put it in the
// future; reporting a negative age would credit the caller with time that has
// not passed. A zero timestamp (nothing running) is likewise zero age.
func ageSince(t time.Time) time.Duration {
	if t.IsZero() {
		return 0
	}
	if age := time.Since(t); age > 0 {
		return age
	}
	return 0
}

// isJobService reports a service swarm will not restart after a clean exit:
// one of swarm's native job modes, or a normal service with a restart policy
// that declines to restart it — the shape init and migration steps in charts
// have long used, there being no depends_on in swarm.
//
// An omitted restart policy means "any", swarm's default, which is not a job.
func isJobService(svc swarm.Service) bool {
	if isNativeJob(svc) {
		return true
	}
	rp := svc.Spec.TaskTemplate.RestartPolicy
	if rp == nil {
		return false
	}
	switch rp.Condition {
	case swarm.RestartPolicyConditionNone, swarm.RestartPolicyConditionOnFailure:
		return true
	default:
		return false
	}
}

// isNativeJob reports swarm's own job modes, which `docker stack deploy`
// renders from `deploy.mode: replicated-job` and `global-job`.
func isNativeJob(svc swarm.Service) bool {
	return svc.Spec.Mode.ReplicatedJob != nil || svc.Spec.Mode.GlobalJob != nil
}

// inCurrentJobIteration reports a task belonging to the job's current run.
func inCurrentJobIteration(svc swarm.Service, t swarm.Task) bool {
	return svc.JobStatus != nil && t.JobIteration != nil && t.JobIteration.Index == svc.JobStatus.JobIteration.Index
}

// neverRestarts reports a restart policy of "none": swarm leaves a task that
// ended exactly where it is, whether it exited 0 or was rejected by every node.
// "on-failure" is a job by isJobService's reckoning but not this one, because
// swarm does replace its failed tasks.
func neverRestarts(svc swarm.Service) bool {
	rp := svc.Spec.TaskTemplate.RestartPolicy
	return rp != nil && rp.Condition == swarm.RestartPolicyConditionNone
}

// restingRun reports a slot swarm is holding between runs, and returns the task
// to judge it by.
//
// Under a restart policy that restarts a clean exit, swarm creates the
// replacement the moment a task ends and holds it at desired state "ready" until
// restart_policy.delay has passed. For that whole delay the slot's newest task
// has done nothing yet; what the slot has done is the run before it, and only a
// run that completed counts. A rolling update's replacement waits at "ready"
// too, but behind a task that was running, never one that completed.
func restingRun(newest swarm.Task, tasks []swarm.Task) (swarm.Task, bool) {
	if newest.DesiredState != swarm.TaskStateReady {
		return newest, false
	}
	slot := taskSlotKey(newest)
	var prev swarm.Task
	for _, t := range tasks {
		if t.ServiceID == newest.ServiceID && taskSlotKey(t) == slot &&
			t.CreatedAt.Before(newest.CreatedAt) && t.CreatedAt.After(prev.CreatedAt) {
			prev = t
		}
	}
	if prev.Status.State != swarm.TaskStateComplete {
		return newest, false
	}
	return prev, true
}

// restartDelay is restart_policy.delay, zero when unset: swarm's 5s default then,
// which no stability window is shorter than.
func restartDelay(svc swarm.Service) time.Duration {
	rp := svc.Spec.TaskTemplate.RestartPolicy
	if rp == nil || rp.Delay == nil {
		return 0
	}
	return *rp.Delay
}

// isDeadTaskState reports the terminal states a task reaches without having done
// its work. Complete is deliberately absent — that is success for a one-shot.
// Shutdown is absent too: swarm stops a task deliberately, which is not a
// failure of the task.
func isDeadTaskState(state swarm.TaskState) bool {
	switch state {
	case swarm.TaskStateFailed, swarm.TaskStateRejected, swarm.TaskStateOrphaned:
		return true
	default:
		return false
	}
}

// DesiredReplicas is the service's target task count against this snapshot: the
// declared replicas, or for a global service one per node that can currently run
// one. Exported for callers outside this package that would otherwise duplicate
// the mode switch and get the global case wrong (issues #480, #643).
func (snap *SwarmSnapshot) DesiredReplicas(svc swarm.Service) int {
	return desiredOverNodes(svc, schedulableNodes(snap))
}

// desiredOverNodes is the target task count. For a global service that is one
// per schedulable node the placement constraints admit, so draining a node
// lowers the target rather than making the service permanently short, and a
// service pinned to the managers is not measured against the workers too.
//
// A replicated service's declared count is its target wherever the replicas can
// land, which is what swarm reports and what --wait must keep waiting for: a
// constraint no node satisfies leaves it pending, not converged.
//
// A job's target is completions: TotalCompletions for a replicated job, and for
// a global job one per eligible node, which is where swarmkit's global job
// reconciler creates a task each run.
func desiredOverNodes(svc swarm.Service, nodes []swarm.Node) int {
	switch {
	case svc.Spec.Mode.Replicated != nil && svc.Spec.Mode.Replicated.Replicas != nil:
		return int(*svc.Spec.Mode.Replicated.Replicas)
	case svc.Spec.Mode.ReplicatedJob != nil && svc.Spec.Mode.ReplicatedJob.TotalCompletions != nil:
		return int(*svc.Spec.Mode.ReplicatedJob.TotalCompletions)
	case svc.Spec.Mode.Global != nil, svc.Spec.Mode.GlobalJob != nil:
		return eligibleNodeCount(svc, nodes)
	default:
		return 1
	}
}

func updateState(svc swarm.Service) string {
	if svc.UpdateStatus == nil {
		return ""
	}
	return string(svc.UpdateStatus.State)
}

// taskSpecChanged reports that the service's last update changed its task
// template. PreviousSpec is nil until the first update, and a service never
// updated has no update to wait for.
func taskSpecChanged(svc swarm.Service) bool {
	return svc.PreviousSpec != nil && !reflect.DeepEqual(svc.Spec.TaskTemplate, svc.PreviousSpec.TaskTemplate)
}

// runsPreviousSpec reports a task created from the spec the service's last update
// replaced. The API names the runtime on a service's template and leaves it off a
// task's, so it is not compared.
func runsPreviousSpec(t swarm.Task, svc swarm.Service) bool {
	if svc.PreviousSpec == nil {
		return false
	}
	has, prev := t.Spec, svc.PreviousSpec.TaskTemplate
	has.Runtime, prev.Runtime = "", ""
	return reflect.DeepEqual(has, prev)
}

// placementOnly reports that the service's last update changed its task
// template's Placement and nothing else in it.
func placementOnly(svc swarm.Service) bool {
	if svc.PreviousSpec == nil {
		return false
	}
	now, prev := svc.Spec.TaskTemplate, svc.PreviousSpec.TaskTemplate
	if reflect.DeepEqual(now.Placement, prev.Placement) {
		return false
	}
	now.Placement, prev.Placement = nil, nil
	return reflect.DeepEqual(now, prev)
}

// updateStartedAt is swarm's UpdateStatus.StartedAt, zero when there is none.
func updateStartedAt(svc swarm.Service) time.Time {
	if svc.UpdateStatus == nil || svc.UpdateStatus.StartedAt == nil {
		return time.Time{}
	}
	return *svc.UpdateStatus.StartedAt
}

// DefaultMonitor is UpdateConfig.Monitor when a service sets none, swarm's
// default and the Docker CLI's: the window after a task's creation in which its
// exit still counts against a rollout.
const DefaultMonitor = 5 * time.Second

func monitorWindow(svc swarm.Service) time.Duration {
	if svc.Spec.UpdateConfig == nil {
		return 0
	}
	return svc.Spec.UpdateConfig.Monitor
}
