package main

import (
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/realtime"
)

type recordingDaemonWakeup struct {
	taskAvailable []string
	taskTerminal  []string
}

func (r *recordingDaemonWakeup) NotifyTaskAvailable(runtimeID, taskID string) {
	r.taskAvailable = append(r.taskAvailable, runtimeID+":"+taskID)
}

func (r *recordingDaemonWakeup) NotifyTaskTerminal(runtimeID, taskID string) {
	r.taskTerminal = append(r.taskTerminal, runtimeID+":"+taskID)
}

// M-949 restored the daemon wakeup -> TaskService.TerminalWakeup wiring that
// the v0.15.0 merge dropped. Without it the terminal wakeup is never wired
// even though the daemon notifier implements TaskTerminalNotifier.
func TestDaemonWakeupWiresTaskTerminalNotifier(t *testing.T) {
	wakeup := &recordingDaemonWakeup{}
	_, h := NewRouterWithOptions(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{DaemonWakeup: wakeup})
	if h.TaskService == nil {
		t.Fatal("TaskService is nil")
	}
	if h.TaskService.TerminalWakeup == nil {
		t.Fatal("TaskService.TerminalWakeup is nil; RouterOptions.DaemonWakeup implementing TaskTerminalNotifier must be wired into TerminalWakeup")
	}

	h.TaskService.TerminalWakeup.NotifyTaskTerminal("runtime-1", "task-1")
	if len(wakeup.taskTerminal) != 1 || wakeup.taskTerminal[0] != "runtime-1:task-1" {
		t.Fatalf("terminal wakeup calls = %#v, want [runtime-1:task-1]", wakeup.taskTerminal)
	}
	if len(wakeup.taskAvailable) != 0 {
		t.Fatalf("terminal wakeup also fired task-available: %#v", wakeup.taskAvailable)
	}
}

// M-949 restored the Redis TaskSupplementClaimGate wiring dropped in
// v0.15.0: present whenever Redis is configured, nil without Redis.
func TestRedisConfigWiresTaskSupplementClaimGate(t *testing.T) {
	_, withoutRedis := NewRouterWithOptions(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	if withoutRedis.TaskSupplementClaimGate != nil {
		t.Fatal("TaskSupplementClaimGate set without Redis; want nil")
	}

	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	defer rdb.Close()
	_, withRedis := NewRouterWithOptions(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, rdb, RouterOptions{})
	if withRedis.TaskSupplementClaimGate == nil {
		t.Fatal("TaskSupplementClaimGate is nil with Redis configured; M-949 restored this wiring")
	}
	if _, ok := withRedis.TaskSupplementClaimGate.(*handler.RedisTaskSupplementClaimGate); !ok {
		t.Fatalf("TaskSupplementClaimGate = %T, want *handler.RedisTaskSupplementClaimGate", withRedis.TaskSupplementClaimGate)
	}
}
