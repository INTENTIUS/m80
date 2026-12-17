package vms

import (
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/images"
	"github.com/intentius/m80/internal/limits"
	"github.com/intentius/m80/internal/store"
)

// #70: the quota check and the publish were two steps, and an image delete
// checked for running VMs and then deleted. These run the real images, vms
// and limits services together, wired as cmd/m80 wires them, and release
// concurrent requests at once.

type wired struct {
	*harness
	images *images.Service
	arn    string
}

func newWired(t *testing.T, cfg limits.Config) *wired {
	t.Helper()
	clk := clock.NewTest(time.Date(2026, 7, 30, 6, 0, 0, 0, time.UTC))
	st := store.New()
	srv := api.NewServer(clk, st, "test")
	imgs := images.NewService(clk, st, hop)
	svc := NewService(clk, st, hop)
	images.Register(srv, imgs, svc)
	Register(srv, svc, imgs, limits.NewService(clk, cfg))
	w := &wired{harness: &harness{srv: srv, svc: svc, clk: clk, st: st}, images: imgs}
	rec, doc := w.do("POST", "/2025-09-09/microvm-images", map[string]any{
		"name":         "img",
		"baseImageArn": "arn:aws:lambda:us-east-1:aws:microvm-image:al2023-1",
		"buildRoleArn": "arn:aws:iam::123456789012:role/build",
		"codeArtifact": map[string]any{"uri": "s3://bucket/code.zip"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create image: status %d (%s)", rec.Code, rec.Body.String())
	}
	w.arn = doc["imageArn"].(string)
	clk.Advance(4 * hop)
	return w
}

// release starts n goroutines that each call fn once, all at the same time,
// and returns the status codes they got.
func release(n int, fn func(i int) int) []int {
	codes := make([]int, n)
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-start
			codes[i] = fn(i)
		}(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
	return codes
}

func tally(codes []int) map[int]int {
	out := map[int]int{}
	for _, c := range codes {
		out[c]++
	}
	return out
}

func TestConcurrentRunsCannotPassAVMCountCeilingTogether(t *testing.T) {
	for round := 0; round < 20; round++ {
		w := newWired(t, limits.Config{MaxMicrovms: 1})
		codes := release(64, func(int) int {
			rec, _ := w.do("POST", "/2025-09-09/microvms", map[string]any{"imageIdentifier": w.arn})
			return rec.Code
		})
		got := tally(codes)
		if got[http.StatusOK] != 1 || got[http.StatusPaymentRequired] != 63 {
			t.Fatalf("round %d: statuses %v, want one 200 and 63 402", round, got)
		}
		if _, live := w.svc.Allocated(region); live != 1 {
			t.Fatalf("round %d: %d live VMs, want 1", round, live)
		}
	}
}

// The recorded ceiling shape: memory, 4096 MiB, two VMs at the default tier.
func TestConcurrentRunsCannotPassTheMemoryCeilingTogether(t *testing.T) {
	for round := 0; round < 20; round++ {
		w := newWired(t, limits.Config{MaxAccountMemoryMiB: 4096})
		codes := release(64, func(int) int {
			rec, _ := w.do("POST", "/2025-09-09/microvms", map[string]any{"imageIdentifier": w.arn})
			return rec.Code
		})
		if got := tally(codes); got[http.StatusOK] != 2 {
			t.Fatalf("round %d: statuses %v, want two 200", round, got)
		}
		if mem, _ := w.svc.Allocated(region); mem != 4096 {
			t.Fatalf("round %d: %d MiB allocated, want 4096", round, mem)
		}
	}
}

// Same ceiling, and every run retries with one clientToken: one VM, and
// every caller gets it.
func TestConcurrentRetriesWithOneTokenLaunchOnce(t *testing.T) {
	w := newWired(t, limits.Config{})
	ids := make([]string, 32)
	release(32, func(i int) int {
		rec, doc := w.do("POST", "/2025-09-09/microvms", map[string]any{"imageIdentifier": w.arn, "clientToken": "once"})
		ids[i], _ = doc["microvmId"].(string)
		return rec.Code
	})
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("ids %v, want one id for every caller", ids)
		}
	}
	if n := len(w.svc.List(region)); n != 1 {
		t.Errorf("%d VMs, want 1", n)
	}
}

// A delete and a crowd of runs released together. Either the delete wins and
// no VM exists, or a run wins and the delete is refused. A delete that
// succeeds with a VM left running on the image is the bug.
func TestRunAndImageDeleteCannotInterleave(t *testing.T) {
	outcomes := map[bool]int{}
	for round := 0; round < 40; round++ {
		w := newWired(t, limits.Config{})
		const runs = 16
		codes := release(runs+1, func(i int) int {
			if i == runs/2 {
				rec, _ := w.do("DELETE", "/2025-09-09/microvm-images/"+w.arn, nil)
				return -rec.Code
			}
			rec, _ := w.do("POST", "/2025-09-09/microvms", map[string]any{"imageIdentifier": w.arn})
			return rec.Code
		})
		deleted := codes[runs/2] == -http.StatusOK
		started := w.svc.HasRunningVMs(region, w.arn)
		if deleted && started {
			t.Fatalf("round %d: the image was deleted with a VM running on it (statuses %v)", round, tally(codes))
		}
		if !deleted && !started {
			t.Fatalf("round %d: the delete was refused and no VM runs (statuses %v)", round, tally(codes))
		}
		// A delete that won came before every run, so every run is a miss.
		if deleted {
			for i, c := range codes {
				if i != runs/2 && c != http.StatusNotFound {
					t.Fatalf("round %d: run status %d", round, c)
				}
			}
		}
		outcomes[deleted]++
	}
	t.Logf("delete won %d rounds, a run won %d", outcomes[true], outcomes[false])
}

// Each architecture's pool binds on its own: an ARM_64 pool full leaves x86
// free, and the account ceiling, untouched here, still applies on top.
func TestArchitectureMemoryPools(t *testing.T) {
	clk := clock.NewTest(time.Date(2026, 7, 30, 6, 0, 0, 0, time.UTC))
	svc := NewService(clk, store.New(), hop)
	q := limits.NewService(clk, limits.Config{MaxAccountMemoryMiB: 8192, MaxArm64MemoryMiB: 2048, MaxX8664MemoryMiB: 4096})
	run := func(arch string) error {
		_, err := svc.RunWithin("r", Spec{ImageArn: "a", ImageVersion: "1.0", MemoryMiB: 2048, Architecture: arch}, q)
		return err
	}
	if err := run("ARM_64"); err != nil {
		t.Fatal(err)
	}
	var qe *QuotaError
	if err := run("ARM_64"); !errors.As(err, &qe) || qe.Architecture != "ARM_64" {
		t.Errorf("second ARM_64: %v", err)
	}
	if err := run("X86_64"); err != nil {
		t.Errorf("first X86_64: %v", err)
	}
	if err := run("X86_64"); err != nil {
		t.Errorf("second X86_64: %v", err)
	}
	if err := run("X86_64"); !errors.As(err, &qe) {
		t.Errorf("x86 over its pool: %v", err)
	}
}

// With only the account flag set, a run is decided by the account ceiling
// alone, whatever its architecture.
func TestPoolsOffLeaveTheCeilingAlone(t *testing.T) {
	clk := clock.NewTest(time.Date(2026, 7, 30, 6, 0, 0, 0, time.UTC))
	svc := NewService(clk, store.New(), hop)
	q := limits.NewService(clk, limits.Config{MaxAccountMemoryMiB: limits.DefaultAccountMemoryMiB})
	for i, arch := range []string{"ARM_64", "X86_64"} {
		if _, err := svc.RunWithin("r", Spec{MemoryMiB: 2048, Architecture: arch}, q); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	var qe *QuotaError
	if _, err := svc.RunWithin("r", Spec{MemoryMiB: 2048}, q); !errors.As(err, &qe) || qe.Architecture != "" {
		t.Errorf("third run: %v", err)
	}
}
