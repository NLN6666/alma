package delivery

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// AD0 lease baseline: 90s execution lease, 30s renew cadence, 15s safety margin.
	DefaultLeaseDuration = 90 * time.Second
	DefaultRenewCadence  = 30 * time.Second
	DefaultSafetyMargin  = 15 * time.Second
)

var (
	ErrLeaseExpiredOrUnsafe = errors.New("delivery: execution lease expired or within safety margin")
	ErrGenerationSuperseded = errors.New("delivery: execution lease generation superseded")
)

// ExecutionLeaseState tracks one execution's serialized version and monotonic deadline.
type ExecutionLeaseState struct {
	ExecutionID      string
	ExecutionCycle   int64
	ExecutionVersion int64
	LeaseGeneration  int64
	// MonotonicDeadline is computed from serverTime + leaseExpiresAt mapped onto monotonic time.
	MonotonicDeadline time.Time
	ServerOffset      time.Duration
	Frozen            bool
}

// ExecutionSerializer serializes ALL version-mutating operations on a single execution:
// C05 (renew_execution_lease), report_execution_progress, bind_execution_pull,
// begin_revision, and submit_execution. This prevents background lease renewal from
// racing against a runner holding a stale executionVersion (ARC 2.5, B11).
type ExecutionSerializer struct {
	mu           sync.Mutex
	state        ExecutionLeaseState
	safetyMargin time.Duration
	nowFn        func() time.Time
	cancelFn     context.CancelFunc
}

// NewExecutionSerializer creates a per-execution version serializer.
func NewExecutionSerializer(init ExecutionLeaseState, safetyMargin time.Duration, nowFn func() time.Time) *ExecutionSerializer {
	if safetyMargin <= 0 {
		safetyMargin = DefaultSafetyMargin
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ExecutionSerializer{
		state:        init,
		safetyMargin: safetyMargin,
		nowFn:        nowFn,
	}
}

// SetCancel attaches a cancel function invoked if lease renewal fails permanently
// or another device supersedes the lease generation.
func (es *ExecutionSerializer) SetCancel(cancel context.CancelFunc) {
	es.mu.Lock()
	es.cancelFn = cancel
	es.mu.Unlock()
}

// State returns a snapshot of the current serialized execution state.
func (es *ExecutionSerializer) State() ExecutionLeaseState {
	es.mu.Lock()
	defer es.mu.Unlock()
	return es.state
}

// SyncServerTime updates the monotonic deadline using server-provided current time
// and server-provided lease expiration timestamp so local wall-clock jumps never
// corrupt lease remaining calculations.
func (es *ExecutionSerializer) SyncServerTime(serverNow, leaseExpiresAt time.Time) {
	es.mu.Lock()
	defer es.mu.Unlock()
	localNow := es.nowFn()
	remaining := leaseExpiresAt.Sub(serverNow)
	es.state.ServerOffset = serverNow.Sub(localNow)
	es.state.MonotonicDeadline = localNow.Add(remaining)
}

// Remaining returns the estimated remaining lease duration using monotonic time.
func (es *ExecutionSerializer) Remaining() time.Duration {
	es.mu.Lock()
	defer es.mu.Unlock()
	if es.state.MonotonicDeadline.IsZero() {
		return 0
	}
	return es.state.MonotonicDeadline.Sub(es.nowFn())
}

// Freeze stops any further external writes on this execution (e.g. on wake/revoke/takeover).
func (es *ExecutionSerializer) Freeze() {
	es.mu.Lock()
	es.state.Frozen = true
	cancel := es.cancelFn
	es.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// CheckLeaseValid verifies the execution serializer is neither frozen, superseded,
// missing a verified deadline, nor within the lease safety margin before starting
// external Git/PR/model side effects (P0-4 / Round-2 #4).
func (es *ExecutionSerializer) CheckLeaseValid(expectedLeaseGen int64) error {
	es.mu.Lock()
	defer es.mu.Unlock()
	if es.state.Frozen {
		return ErrLeaseExpiredOrUnsafe
	}
	if expectedLeaseGen > 0 && es.state.LeaseGeneration != expectedLeaseGen {
		return ErrGenerationSuperseded
	}
	if es.state.MonotonicDeadline.IsZero() || es.state.MonotonicDeadline.Sub(es.nowFn()) < es.safetyMargin {
		return ErrLeaseExpiredOrUnsafe
	}
	return nil
}

// WithWrite serializes a version-checked write (progress, bind, revision, submit)
// against concurrent C05 renewals. It refuses writes when frozen, missing a verified
// lease deadline, or when remaining lease time is below the safety margin.
func (es *ExecutionSerializer) WithWrite(ctx context.Context, expectedLeaseGen int64, fn func(cur ExecutionLeaseState) (nextVersion int64, serverNow time.Time, leaseExp time.Time, err error)) error {
	es.mu.Lock()
	defer es.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if es.state.Frozen {
		return ErrLeaseExpiredOrUnsafe
	}
	if expectedLeaseGen > 0 && es.state.LeaseGeneration != expectedLeaseGen {
		return ErrGenerationSuperseded
	}
	if es.state.MonotonicDeadline.IsZero() || es.state.MonotonicDeadline.Sub(es.nowFn()) < es.safetyMargin {
		return ErrLeaseExpiredOrUnsafe
	}
	nextVer, srvNow, leaseExp, err := fn(es.state)
	if err != nil {
		return err
	}
	if nextVer > es.state.ExecutionVersion {
		es.state.ExecutionVersion = nextVer
	}
	if !srvNow.IsZero() && !leaseExp.IsZero() {
		es.state.MonotonicDeadline = es.nowFn().Add(leaseExp.Sub(srvNow))
	}
	return nil
}

// Renew executes a serialized C05 lease renewal, updating executionVersion and
// monotonic deadline atomically before any subsequent write can observe the state.
// If renewFn returns an error indicating lost ownership or expired lease, Freeze is invoked.
func (es *ExecutionSerializer) Renew(ctx context.Context, renewFn func(cur ExecutionLeaseState) (nextVersion int64, nextGen int64, serverNow time.Time, leaseExp time.Time, err error)) error {
	es.mu.Lock()
	if es.state.Frozen {
		es.mu.Unlock()
		return ErrLeaseExpiredOrUnsafe
	}
	cur := es.state
	nextVer, nextGen, srvNow, leaseExp, err := renewFn(cur)
	if err != nil {
		es.state.Frozen = true
		cancel := es.cancelFn
		es.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return err
	}
	if nextGen > 0 && cur.LeaseGeneration > 0 && nextGen != cur.LeaseGeneration {
		es.state.Frozen = true
		cancel := es.cancelFn
		es.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return ErrGenerationSuperseded
	}
	if nextVer > es.state.ExecutionVersion {
		es.state.ExecutionVersion = nextVer
	}
	if nextGen > 0 {
		es.state.LeaseGeneration = nextGen
	}
	if !srvNow.IsZero() && !leaseExp.IsZero() {
		es.state.MonotonicDeadline = es.nowFn().Add(leaseExp.Sub(srvNow))
	}
	es.mu.Unlock()
	return nil
}

// StartMaintenanceLoop runs an independent lease-renewal goroutine on cadence
// (default 30s) so long tests or model calls never drop their lease (B11).
func (es *ExecutionSerializer) StartMaintenanceLoop(ctx context.Context, cadence time.Duration, renewFn func(cur ExecutionLeaseState) (nextVersion int64, nextGen int64, serverNow time.Time, leaseExp time.Time, err error)) (stop func()) {
	if cadence <= 0 {
		cadence = DefaultRenewCadence
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(cadence)
		defer ticker.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				if err := es.Renew(loopCtx, renewFn); err != nil {
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
