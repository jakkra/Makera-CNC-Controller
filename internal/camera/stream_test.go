package camera

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamDropsBacklogAndShutsDown(t *testing.T) {
	var s stream
	defer s.close()
	var opened atomic.Int32
	produce := func(ctx context.Context, send func(Frame)) error {
		opened.Add(1)
		send(Frame{Data: []byte{1}})
		<-ctx.Done()
		return ctx.Err()
	}
	blocked := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var sent func(Frame)
	done := make(chan error, 1)
	go func() {
		done <- s.watch(ctx, func(ctx context.Context, publish func(Frame)) error {
			sent = publish
			return produce(ctx, publish)
		}, 4*time.Second, func(f Frame) error {
			if f.Data[0] == 1 {
				close(blocked)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				return nil
			}
			if f.Data[0] != 99 {
				return errors.New("slow client got backlog")
			}
			return io.EOF
		})
	}()
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for i := 2; i <= 99; i++ {
		sent(Frame{Data: []byte{byte(i)}})
	}
	if err := s.watch(ctx, produce, time.Second, func(f Frame) error {
		if f.Data[0] != 99 {
			return errors.New("new client missed latest picture")
		}
		return io.EOF
	}); err != io.EOF {
		t.Fatal(err)
	}
	if opened.Load() != 1 {
		t.Fatal("multiple producers")
	}
	close(release)
	if err := <-done; err != io.EOF {
		t.Fatal(err)
	}
	s.close()
	if err := s.watch(ctx, produce, time.Second, nil); err != context.Canceled {
		t.Fatal("reopened closed manager")
	}
}

func TestStreamWatchdogCancelsSilentSource(t *testing.T) {
	var s stream
	defer s.close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := s.watch(ctx, func(ctx context.Context, publish func(Frame)) error {
		<-ctx.Done()
		return ctx.Err()
	}, 20*time.Millisecond, nil)
	if !errors.Is(err, context.Canceled) || ctx.Err() != nil {
		t.Fatalf("watchdog: %v, caller: %v", err, ctx.Err())
	}
}
