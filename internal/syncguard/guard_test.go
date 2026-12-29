package syncguard

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGuard_MutualExclusionAndParallelDifferentHashes(t *testing.T) {
	t.Parallel()

	guard := New()
	ctx := t.Context()

	release1, err := guard.Lock(ctx, "hash-1")
	require.NoError(t, err)

	// Другой хеш не блокируется.
	release2, err := guard.Lock(ctx, "hash-2")
	require.NoError(t, err)
	release2()

	// Тот же хеш ждёт освобождения.
	acquired := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		rel, lockErr := guard.Lock(ctx, " hash-1 ")
		if lockErr != nil {
			errCh <- lockErr
			return
		}
		close(acquired)
		rel()
		errCh <- nil
	}()

	select {
	case <-acquired:
		t.Fatal("same hash lock acquired while still held")
	case <-time.After(30 * time.Millisecond):
	}

	// Повторный вызов release1 идемпотентен и безопасен.
	release1()
	release1()

	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("waiting goroutine did not acquire lock after release")
	}
	require.NoError(t, <-errCh)
}

func TestGuard_ContextCancelWhileWaiting(t *testing.T) {
	t.Parallel()

	guard := New()
	release, err := guard.Lock(t.Context(), "hash-cancel")
	require.NoError(t, err)

	waitCtx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()

	_, err = guard.Lock(waitCtx, "hash-cancel")
	require.ErrorIs(t, err, context.DeadlineExceeded)

	release()

	// После отмены ожидания следующая блокировка работает штатно.
	releaseAfter, err := guard.Lock(t.Context(), "hash-cancel")
	require.NoError(t, err)
	releaseAfter()
}

func TestGuard_EmptyHashIsNoOp(t *testing.T) {
	t.Parallel()

	guard := New()
	release, err := guard.Lock(t.Context(), "   ")
	require.NoError(t, err)
	release()
}
