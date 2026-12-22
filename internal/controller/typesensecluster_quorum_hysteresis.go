package controller

import (
	"fmt"
	"sync"
	"time"

	tsv1alpha1 "github.com/akyriako/typesense-operator/api/v1alpha1"
)

// quorumDowngradeGracePeriod is how long an ElectionDeadlock must persist
// before downgradeQuorum is allowed to scale the StatefulSet down to 1 replica.
//
// A transient deadlock is normal during pod churn: when a pod is rescheduled its
// IP changes, the nodes ConfigMap is rewritten and every pod is force-patched,
// which briefly leaves the cluster with no leader. That is self-healing and must
// not be met with a destructive downgrade. Only a deadlock that outlasts this
// grace period is treated as genuine.
const quorumDowngradeGracePeriod = 3 * time.Minute

// nodeLoadingGracePeriod is how long an ElectionDeadlock is tolerated while a
// node is still loading its data. Loading takes far longer than
// quorumDowngradeGracePeriod (about 14 minutes for typesense-global-2), and a
// node that finishes restores the majority without losing anything. The limit
// keeps a node that never finishes from blocking the recovery forever.
const nodeLoadingGracePeriod = 30 * time.Minute

// deadlockObservations tracks, per cluster, when an ElectionDeadlock was first
// observed. The operator runs as a single leader-elected instance, so in-memory
// state is sufficient; losing it merely means the grace period restarts.
type deadlockObservations struct {
	mu        sync.Mutex
	grace     time.Duration
	firstSeen map[string]time.Time
}

func newDeadlockObservations(grace time.Duration) *deadlockObservations {
	return &deadlockObservations{
		grace:     grace,
		firstSeen: make(map[string]time.Time),
	}
}

// observe records an ElectionDeadlock for the cluster at the given time and
// reports whether the grace period has now elapsed, i.e. a downgrade may proceed,
// and how long the deadlock has lasted so far.
func (d *deadlockObservations) observe(key string, now time.Time) (bool, time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()

	first, seen := d.firstSeen[key]
	if !seen {
		d.firstSeen[key] = now
		return false, 0
	}

	age := now.Sub(first)
	return age >= d.grace, age
}

// reset clears any recorded observation for the cluster.
func (d *deadlockObservations) reset(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.firstSeen, key)
}

// recordDeadlock records an ElectionDeadlock observation and reports whether the
// grace period has elapsed, i.e. a destructive downgrade may proceed, and how
// long the deadlock has lasted so far.
func (r *TypesenseClusterReconciler) recordDeadlock(key string) (bool, time.Duration) {
	if r.deadlockObservations == nil {
		return true, 0
	}

	return r.deadlockObservations.observe(key, time.Now())
}

// clearDeadlock forgets any recorded ElectionDeadlock observation.
func (r *TypesenseClusterReconciler) clearDeadlock(key string) {
	if r.deadlockObservations == nil {
		return
	}

	r.deadlockObservations.reset(key)
}

// quorumKey identifies a cluster for deadlock-observation tracking.
func quorumKey(ts *tsv1alpha1.TypesenseCluster) string {
	return fmt.Sprintf("%s/%s", ts.Namespace, ts.Name)
}

// hasLoadedData reports whether the node serves its data from memory. Without a
// leader such a node reports itself as unhealthy, so its health says nothing
// about whether the data is there.
func (s NodeStatus) hasLoadedData() bool {
	switch s.State {
	case LeaderState, FollowerState, CandidateState:
		return s.CommittedIndex > 0
	default:
		return false
	}
}

// shouldWaitForNodes reports whether a persisting ElectionDeadlock should be
// left alone for now, and why. The downgrade keeps only the survivor (pod 0), so
// it waits while a node is still loading, and while a node other than the
// survivor is the one that has the data.
func shouldWaitForNodes(nodesStatus map[string]NodeStatus, survivor string, deadlockAge time.Duration) (bool, string) {
	if deadlockAge >= nodeLoadingGracePeriod {
		return false, ""
	}

	loaded := false
	for _, status := range nodesStatus {
		if status.State == NotReadyState {
			return true, "a node is still loading its data"
		}

		if status.hasLoadedData() {
			loaded = true
		}
	}

	if loaded && !nodesStatus[survivor].hasLoadedData() {
		return true, "scaling down would delete the only nodes with loaded data"
	}

	return false, ""
}

// shouldPurgePods reports whether a downgrade may delete every pod, including
// the survivor. replicas is the desired size of the StatefulSet: counting only
// the pods that are left would lower the majority to 1 as soon as one of three
// pods is gone. A node with loaded data is never purged.
func shouldPurgePods(healthyNodes, replicas int32, nodesStatus map[string]NodeStatus) bool {
	for _, status := range nodesStatus {
		if status.hasLoadedData() {
			return false
		}
	}

	return healthyNodes == 0 && getMinimumRequiredNodes(int(replicas)) == 1
}
