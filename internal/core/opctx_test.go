package core

import (
	"context"
	"testing"
	"time"
)

// Операция, начатая до блокировки хранилища, прерывается блокировкой, а не завершается после неё.
func TestOpCtxCanceledBySessionTeardown(t *testing.T) {
	sctx, scancel := context.WithCancel(context.Background())
	s := &session{ctx: sctx, cancel: scancel}
	ctx, cancel := s.opCtx(context.Background())
	defer cancel()
	select {
	case <-ctx.Done():
		t.Fatal("контекст отменён раньше времени")
	default:
	}
	s.cancel()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("блокировка не отменила операцию")
	}
	// контекст после блокировки сразу отменён
	ctx2, cancel2 := s.opCtx(context.Background())
	defer cancel2()
	if ctx2.Err() == nil {
		select {
		case <-ctx2.Done():
		case <-time.After(time.Second):
			t.Fatal("новая операция после блокировки не отменена")
		}
	}
}
