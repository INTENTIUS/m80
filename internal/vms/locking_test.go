package vms

import (
	"sync"
	"testing"
	"time"

	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/images"
	"github.com/intentius/m80/internal/limits"
	"github.com/intentius/m80/internal/store"
)

// Suspend and Resume check for a terminated VM under the lock that makes the
// change, so a terminate racing them is either refused or wins outright.
func TestSuspendAndResumeRefuseATerminatedVMThemselves(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	id, _ := h.run(t)
	h.clk.Advance(hop)
	vm := h.vm(t, id)
	h.svc.Terminate(vm)
	h.clk.Advance(hop)
	if err := h.svc.Suspend(vm); err != ErrTerminated {
		t.Errorf("Suspend on a terminated VM: %v, want ErrTerminated", err)
	}
	if err := h.svc.Resume(vm); err != ErrTerminated {
		t.Errorf("Resume on a terminated VM: %v, want ErrTerminated", err)
	}
	if got := h.state(t, id); got != StateTerminated {
		t.Errorf("state %s, want TERMINATED", got)
	}
}

// The channel Admit hands back closes when the VM leaves RUNNING, by suspend
// or by terminate, so a proxied connection can end with it (#120).
func TestAdmitLeftClosesWhenTheVMLeavesRunning(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	closed := func(c <-chan struct{}) bool {
		select {
		case <-c:
			return true
		default:
			return false
		}
	}

	id := h.runIdle(t, 900, 1800)
	_, left, ok := h.svc.Admit(region, id)
	if !ok {
		t.Fatal("Admit refused a RUNNING VM")
	}
	if _, again, _ := h.svc.Admit(region, id); again != left {
		t.Error("two admits in one RUNNING period got different channels")
	}
	if closed(left) {
		t.Fatal("closed while the VM is RUNNING")
	}
	h.do("POST", "/2025-09-09/microvms/"+id+"/suspend", nil)
	if !closed(left) {
		t.Error("still open after suspend")
	}

	other := h.runIdle(t, 900, 1800)
	_, left, _ = h.svc.Admit(region, other)
	h.svc.Terminate(h.vm(t, other))
	if !closed(left) {
		t.Error("still open after terminate")
	}
}

// Admit is the endpoint's decision and record in one step.
func TestAdmit(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	id := h.runIdle(t, 900, 1800)
	if m, _, ok := h.svc.Admit(region, id); !ok || m != 1 {
		t.Fatalf("Admit on RUNNING = %d %v, want 1 true", m, ok)
	}
	h.do("POST", "/2025-09-09/microvms/"+id+"/suspend", nil)
	h.clk.Advance(hop)
	if _, _, ok := h.svc.Admit(region, id); ok {
		t.Error("Admit woke a VM whose policy does not enable auto-resume")
	}
	if got := h.state(t, id); got != StateSuspended {
		t.Errorf("state %s, want SUSPENDED", got)
	}

	auto := map[string]any{"autoResumeEnabled": true, "maxIdleDurationSeconds": 900, "suspendedDurationSeconds": 1800}
	_, doc := h.runWith(t, map[string]any{"idlePolicy": auto})
	woken := doc["microvmId"].(string)
	h.clk.Advance(hop)
	h.do("POST", "/2025-09-09/microvms/"+woken+"/suspend", nil)
	h.clk.Advance(hop)
	if _, _, ok := h.svc.Admit(region, woken); !ok {
		t.Fatal("Admit refused a SUSPENDED VM with auto-resume")
	}
	if got := h.state(t, woken); got != StateRunning {
		t.Errorf("state %s after Admit woke it, want RUNNING", got)
	}

	h.svc.Terminate(h.vm(t, woken))
	if _, _, ok := h.svc.Admit(region, woken); ok {
		t.Error("Admit took traffic for a TERMINATING VM")
	}
	if _, _, ok := h.svc.Admit(region, "microvm-nope"); ok {
		t.Error("Admit resolved an unknown id")
	}
}

// Every images and vms entry point at once, on the real clock with 1ms hops,
// so build, settle, idle, session-cap and delete timers fire on their own
// goroutines while handlers' service calls run. It asserts nothing beyond
// what -race and a deadlock would show; the images-then-vms lock order is
// what it exercises.
func TestRealClockStressAcrossImagesAndVMs(t *testing.T) {
	st := store.New()
	clk := clock.Real{}
	lim := limits.NewService(clk, limits.Config{MaxAccountMemoryMiB: 8192, MaxConcurrentSnapshotCreates: 2})
	is := images.NewService(clk, st, time.Millisecond)
	is.SnapshotQuota = lim
	vs := NewService(clk, st, time.Millisecond)
	if _, err := is.Create("r", "img", images.Spec{MemoryMiB: 1024}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	arn := "arn:aws:lambda:r:000000000000:microvm-image:img"
	idle, suspended := 60, 0

	stop := make(chan struct{})
	time.AfterFunc(300*time.Millisecond, func() { close(stop) })
	var wg sync.WaitGroup
	loop := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	loop(func() {
		is.RunOn("r", "img", "", func(a, v string, m int, _ string) {
			_, _ = vs.RunWithin("r", Spec{
				ImageArn: a, ImageVersion: v, MemoryMiB: m,
				IdlePolicy:             &IdlePolicy{MaxIdleDurationSeconds: &idle, SuspendedDurationSeconds: &suspended},
				MaximumDurationSeconds: 1,
			}, lim)
		})
	})
	loop(func() {
		for _, v := range vs.Snapshots("r") {
			_ = detail(v)
		}
	})
	loop(func() {
		for _, v := range vs.List("r") {
			_ = vs.Suspend(v)
			_ = vs.Resume(v)
			vs.Admit("r", v.ID)
			vs.Terminate(v)
		}
	})
	loop(func() {
		img, ok := is.Get("r", "img")
		if !ok {
			_, _ = is.Create("r", "img", images.Spec{MemoryMiB: 1024})
			return
		}
		_, _ = is.Update(img, images.Spec{MemoryMiB: 1024})
		_, _ = is.Delete(img, func() bool { return vs.HasRunningVMs("r", arn) })
		_, _ = is.DeleteVersion(img, "1.0", func() bool { return vs.HasRunningVMsOn("r", arn, "1.0") })
		_ = is.Snapshot(img)
		is.UpdateTags("r", arn, func(t map[string]string) map[string]string { t["a"] = "b"; return t })
		is.Tags("r", arn)
	})
	loop(func() { vs.Allocated("r"); vs.UsesConnector("r", "x"); is.BuildsInFlight("r") })
	wg.Wait()
	time.Sleep(20 * time.Millisecond)
}
