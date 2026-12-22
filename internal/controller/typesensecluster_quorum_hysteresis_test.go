package controller

import (
	"testing"
	"time"
)

const testKey = "typesense-system/typesense-global-2"

// expired drops the deadlock age, which most tests do not look at.
func expired(ok bool, _ time.Duration) bool { return ok }

// TestDeadlockGracePeriodPreventsImmediateDowngrade documents the regression:
// a transient ElectionDeadlock during pod churn must not downgrade on the
// first observation.
func TestDeadlockGracePeriodPreventsImmediateDowngrade(t *testing.T) {
	grace := 3 * time.Minute
	obs := newDeadlockObservations(grace)
	start := time.Now()

	if expired(obs.observe(testKey, start)) {
		t.Fatal("first deadlock observation must not allow a downgrade")
	}

	if expired(obs.observe(testKey, start.Add(grace-time.Second))) {
		t.Fatalf("downgrade allowed before grace period elapsed")
	}

	if !expired(obs.observe(testKey, start.Add(grace))) {
		t.Fatal("downgrade not allowed once grace period elapsed")
	}

	if !expired(obs.observe(testKey, start.Add(grace+time.Hour))) {
		t.Fatal("downgrade not allowed after grace period elapsed")
	}
}

// TestDeadlockObservationsArePerCluster ensures one cluster's deadlock does not
// affect another: cluster b expiring must not let cluster a downgrade early.
func TestDeadlockObservationsArePerCluster(t *testing.T) {
	grace := time.Minute
	obs := newDeadlockObservations(grace)
	start := time.Now()

	if expired(obs.observe("ns/a", start)) {
		t.Fatal("first observation for cluster a must not downgrade")
	}

	// Drive cluster b past its grace period; this must say nothing about a.
	expiredB := false
	for i := 1; i <= 3; i++ {
		if expired(obs.observe("ns/b", start.Add(time.Duration(i)*grace))) {
			expiredB = true
			break
		}
	}
	if !expiredB {
		t.Fatal("cluster b should downgrade after its own grace period")
	}

	// Cluster a has been observed once, only just past its own first sighting.
	if expired(obs.observe("ns/a", start.Add(time.Second))) {
		t.Fatal("cluster a must not downgrade because cluster b expired")
	}
}

// TestDeadlockResetRestartsGracePeriod covers the case where the cluster
// recovers and later deadlocks again: the grace period must restart.
func TestDeadlockResetRestartsGracePeriod(t *testing.T) {
	obs := newDeadlockObservations(time.Minute)
	start := time.Now()

	if expired(obs.observe(testKey, start)) {
		t.Fatal("first observation must not downgrade")
	}

	obs.reset(testKey)

	if expired(obs.observe(testKey, start.Add(time.Hour))) {
		t.Fatal("after reset the grace period must restart from the new time")
	}

	if !expired(obs.observe(testKey, start.Add(time.Hour+time.Minute))) {
		t.Fatal("grace period should elapse relative to the reset observation")
	}
}

// TestObserveIsConcurrencySafe guards the mutex, since reconciles can overlap.
func TestObserveIsConcurrencySafe(t *testing.T) {
	obs := newDeadlockObservations(time.Millisecond)
	start := time.Now()

	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 200; j++ {
				obs.observe(testKey, start)
				obs.reset(testKey)
			}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

const (
	pod0 = "typesense-global-2-sts-0"
	pod1 = "typesense-global-2-sts-1"
	pod2 = "typesense-global-2-sts-2"
)

var (
	loadedNode  = NodeStatus{State: FollowerState, CommittedIndex: 14844443}
	loadingNode = NodeStatus{State: NotReadyState}
	brokenNode  = NodeStatus{State: ErrorState}
)

func TestObserveReportsDeadlockAge(t *testing.T) {
	obs := newDeadlockObservations(3 * time.Minute)
	start := time.Now()

	if _, age := obs.observe(testKey, start); age != 0 {
		t.Fatalf("first observation: got age %s, want 0", age)
	}
	if _, age := obs.observe(testKey, start.Add(5*time.Minute)); age != 5*time.Minute {
		t.Fatalf("got age %s, want 5m", age)
	}
}

// TestSurvivorIsNotPurged replays 2026-12-22 13:40Z: two spot nodes were gone,
// pod 0 had its data but no leader, pod 1 was still loading, and the operator
// deleted both pods.
func TestSurvivorIsNotPurged(t *testing.T) {
	nodes := map[string]NodeStatus{pod0: loadedNode, pod1: loadingNode}

	if wait, _ := shouldWaitForNodes(nodes, pod0, 5*time.Minute); !wait {
		t.Fatal("must wait while pod 1 is still loading")
	}
	if shouldPurgePods(0, 3, nodes) {
		t.Fatal("must not purge the only node with loaded data")
	}
}

func TestShouldWaitForNodes(t *testing.T) {
	tests := []struct {
		name  string
		nodes map[string]NodeStatus
		age   time.Duration
		want  bool
	}{
		{"node loading", map[string]NodeStatus{pod0: loadedNode, pod1: loadingNode}, 5 * time.Minute, true},
		{"loading takes too long", map[string]NodeStatus{pod0: loadedNode, pod1: loadingNode}, nodeLoadingGracePeriod, false},
		{"all loaded, no leader", map[string]NodeStatus{pod0: loadedNode, pod1: loadedNode, pod2: loadedNode}, 5 * time.Minute, false},
		{"only pod 1 has data", map[string]NodeStatus{pod0: brokenNode, pod1: loadedNode}, 5 * time.Minute, true},
		{"only pod 1 has data, too long", map[string]NodeStatus{pod0: brokenNode, pod1: loadedNode}, nodeLoadingGracePeriod, false},
		{"pod 0 missing, pod 1 has data", map[string]NodeStatus{pod1: loadedNode, pod2: brokenNode}, 5 * time.Minute, true},
		{"nobody has data", map[string]NodeStatus{pod0: brokenNode, pod1: brokenNode}, 5 * time.Minute, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, reason := shouldWaitForNodes(tt.nodes, pod0, tt.age); got != tt.want {
				t.Fatalf("got %v (%q), want %v", got, reason, tt.want)
			}
		})
	}
}

func TestShouldPurgePods(t *testing.T) {
	broken := map[string]NodeStatus{pod0: brokenNode, pod1: brokenNode}

	tests := []struct {
		name     string
		healthy  int32
		replicas int32
		nodes    map[string]NodeStatus
		want     bool
	}{
		{"two of three pods left", 0, 3, broken, false},
		{"majority is one, nothing loaded", 0, 1, map[string]NodeStatus{pod0: brokenNode}, true},
		{"majority is one, data loaded", 0, 1, map[string]NodeStatus{pod0: loadedNode}, false},
		{"a node is healthy", 1, 1, map[string]NodeStatus{pod0: brokenNode}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldPurgePods(tt.healthy, tt.replicas, tt.nodes); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}
