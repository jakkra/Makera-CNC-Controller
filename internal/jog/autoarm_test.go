package jog

import (
	"context"
	"testing"
	"time"

	"github.com/uwin/cnc-proxy/internal/client"
)

func TestArmedMovementDisarmsItselfWhenIdle(t *testing.T) {
	mgr, _, cleanup := newJogManager(t)
	defer cleanup()
	mgr.cfg.IdleDisarm = 150 * time.Millisecond

	s, err := mgr.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	drainUntil(t, s, "hello")
	s.Arm(1)
	drainUntil(t, s, "ack")
	if !s.hasLease() {
		t.Fatal("arm did not take the lease")
	}
	notice := drainUntil(t, s, "notice")
	if notice.Code != CodeIdleDisarm || s.hasLease() {
		t.Fatalf("idle notice = %+v lease=%t, want idle disarm and no lease", notice, s.hasLease())
	}
	if err := mgr.arb.WithMachine(true, func(*client.Conn) error { return nil }); err != nil {
		t.Fatalf("machine operation after idle disarm: %v", err)
	}
}

func TestHeldJogInputKeepsMovementArmed(t *testing.T) {
	mgr, _, cleanup := newJogManager(t)
	defer cleanup()
	mgr.cfg.IdleDisarm = 150 * time.Millisecond

	s, err := mgr.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	drainUntil(t, s, "hello")
	s.Arm(1)
	drainUntil(t, s, "ack")
	stop := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(stop) {
		s.SetInput(Input{Deadman: true, Axes: Axes{X: 0.5}})
		time.Sleep(20 * time.Millisecond)
	}
	if !s.hasLease() {
		t.Fatal("movement disarmed while the operator held a jog")
	}
}

func TestStepArmsMovementByItself(t *testing.T) {
	mgr, _, cleanup := newJogManager(t)
	defer cleanup()

	s, err := mgr.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	drainUntil(t, s, "hello")
	s.Step(2, "x", 1)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-s.Events():
			if ev.Type == "error" {
				t.Fatalf("step without arming failed: %+v", ev)
			}
			if ev.Type == "ack" && ev.Seq == 2 {
				if !s.hasLease() {
					t.Fatal("step acknowledged without an armed lease")
				}
				return
			}
		case <-deadline:
			t.Fatal("no ack for the step")
		}
	}
}

func TestStepDoesNotArmWhileAnotherUIHoldsMovement(t *testing.T) {
	mgr, _, cleanup := newJogManager(t)
	defer cleanup()

	owner, err := mgr.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	other, err := mgr.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	drainUntil(t, owner, "hello")
	drainUntil(t, other, "hello")
	owner.Arm(1)
	drainUntil(t, owner, "ack")

	other.Step(2, "x", 1)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-other.Events():
			if ev.Type == "ack" && ev.Seq == 2 {
				t.Fatal("step ran while another UI held movement")
			}
			if ev.Type == "error" && ev.Seq == 2 {
				if other.hasLease() || !owner.hasLease() {
					t.Fatal("the step took movement from its owner")
				}
				return
			}
		case <-deadline:
			t.Fatal("no answer for the step")
		}
	}
}
