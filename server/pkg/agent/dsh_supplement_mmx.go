package agent

import (
	"context"
	"fmt"
	"time"
)

type dshInboxWaiter struct {
	command   string
	startedAt time.Time
	ch        chan dshInboxState
}

func (s *dshRunState) supplementGateChan() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.supplementGate == nil {
		s.supplementGate = make(chan struct{}, 1)
	}
	return s.supplementGate
}

func acquireDshSupplementGate(ctx context.Context, state *dshRunState, mode string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var ended <-chan struct{}
	if mode == "queue" {
		if dshTurnEnded(state) {
			return nil, fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
		}
		ended = dshTurnEndedChan(state)
	}
	gate := state.supplementGateChan()
	select {
	case gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-gate
			return nil, err
		}
		if mode == "queue" && dshTurnEnded(state) {
			<-gate
			return nil, fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
		}
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-ended:
		return nil, fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
	}
}
