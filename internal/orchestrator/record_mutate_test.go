package orchestrator

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The record is readable from the moment admission writes it, so its
// updates after admission (the check run, the Job's name) compare and set
// rather than read and overwrite.

// beforeRecordUpdate runs fn once, just before the first record update
// script goes out.
type beforeRecordUpdate struct {
	once sync.Once
	fn   func()
}

func (h *beforeRecordUpdate) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *beforeRecordUpdate) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if args := cmd.Args(); strings.EqualFold(cmd.Name(), "eval") && len(args) > 1 && args[1] == mutateRecordScript {
			h.once.Do(h.fn)
		}
		return next(ctx, cmd)
	}
}
func (h *beforeRecordUpdate) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRecordStore_AnUpdateNeverBringsBackADeletedRecord(t *testing.T) {
	ctx := context.Background()
	store, client := newTestRecordStore(t)
	require.NoError(t, store.Create(ctx, testRecord("op-1")))

	// The Operation is finalized between the update's read and its write.
	client.AddHook(&beforeRecordUpdate{fn: func() {
		require.NoError(t, store.Delete(ctx, "op-1"))
	}})

	err := store.SetJobName(ctx, "op-1", "turnip-op-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
	n, err := client.Exists(ctx, OperationKey("op-1")).Result()
	require.NoError(t, err)
	assert.Zero(t, n, "the deleted record stays deleted")
}

func TestRecordStore_AnUpdateKeepsAConcurrentStart(t *testing.T) {
	ctx := context.Background()
	store, client := newTestRecordStore(t)
	require.NoError(t, store.Create(ctx, testRecord("op-1")))

	// The Runner starts between the update's read and its write.
	client.AddHook(&beforeRecordUpdate{fn: func() {
		started, _, err := store.MarkStarted(ctx, "op-1")
		require.NoError(t, err)
		require.True(t, started)
	}})

	require.NoError(t, store.SetJobName(ctx, "op-1", "turnip-op-1"))
	rec, err := store.get(ctx, "op-1")
	require.NoError(t, err)
	require.NotNil(t, rec)
	assert.True(t, rec.Started, "the start is not overwritten")
	assert.Equal(t, "turnip-op-1", rec.JobName)
	ttl, err := client.TTL(ctx, OperationKey("op-1")).Result()
	require.NoError(t, err)
	assert.Positive(t, ttl, "the record keeps its TTL")
}
