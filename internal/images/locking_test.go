package images

import (
	"net/http"
	"testing"
	"time"

	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/store"
	"github.com/intentius/m80/internal/vms"
)

// Regression tests for the image state races found reviewing #100: timers and
// handlers that each held the lock, and still undid one another.

func wiredImages(t *testing.T) (*clock.Test, *Service, *vms.Service) {
	t.Helper()
	clk := clock.NewTest(time.Unix(1_800_000_000, 0))
	st := store.New()
	return clk, NewService(clk, st, time.Second), vms.NewService(clk, st, time.Second)
}

func runOn(is *Service, vs *vms.Service, version string) *vms.VM {
	var vm *vms.VM
	is.RunOn(region, "img", version, func(arn, ver string, mem int, _ string) {
		vm, _ = vs.RunWithin(region, vms.Spec{ImageArn: arn, ImageVersion: ver, MemoryMiB: mem}, nil)
	})
	return vm
}

func mustCreate(t *testing.T, is *Service, name string) *Image {
	t.Helper()
	if _, err := is.Create(region, name, Spec{}); err != nil {
		t.Fatal(err)
	}
	img, _ := is.Get(region, name)
	return img
}

// The image settle timer wrote CREATED over a DELETING image, and a run then
// launched on an image its removal timer was about to delete.
func TestSettleDoesNotOverwriteDeleting(t *testing.T) {
	clk, is, vs := wiredImages(t)
	img := mustCreate(t, is, "img")
	clk.Advance(2*time.Second + 100*time.Millisecond) // version built, image settle due at 3s
	arn := imageARN(region, "img")
	if _, err := is.Delete(img, func() bool { return vs.HasRunningVMs(region, arn) }); err != nil {
		t.Fatalf("delete: %v", err)
	}
	clk.Advance(850 * time.Millisecond) // the settle fires, the removal has not
	if got := is.Snapshot(img).State; got != StateDeleting {
		t.Fatalf("state %s after the settle timer, want DELETING", got)
	}
	if vm := runOn(is, vs, ""); vm != nil {
		t.Error("a run launched on a DELETING image")
	}
}

// A settle armed by version 1.0 fired while 2.0 was building and reported the
// image CREATED.
func TestStaleSettleDoesNotOverwriteUpdating(t *testing.T) {
	clk, is, _ := wiredImages(t)
	img := mustCreate(t, is, "img")
	clk.Advance(2*time.Second + 500*time.Millisecond)
	if _, err := is.Update(img, Spec{}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(600 * time.Millisecond) // 1.0's settle comes due
	if s := is.Snapshot(img); s.State != StateUpdating {
		t.Fatalf("state %s while 2.0 builds, want UPDATING", s.State)
	}
	clk.Advance(10 * time.Second)
	if s := is.Snapshot(img); s.State != StateUpdated {
		t.Errorf("state %s after 2.0 built, want UPDATED", s.State)
	}
}

// An update turned a DELETING image UPDATING.
func TestUpdateRefusedWhileDeleting(t *testing.T) {
	clk, is, vs := wiredImages(t)
	img := mustCreate(t, is, "img")
	clk.Advance(10 * time.Second)
	if _, err := is.Delete(img, func() bool { return vs.HasRunningVMs(region, imageARN(region, "img")) }); err != nil {
		t.Fatal(err)
	}
	if _, err := is.Update(img, Spec{}); err != ErrImageDeleting {
		t.Fatalf("update on a DELETING image: %v, want ErrImageDeleting", err)
	}
	if got := is.Snapshot(img).State; got != StateDeleting {
		t.Errorf("state %s, want DELETING", got)
	}
}

func TestUpdateOfADeletingImageIs400(t *testing.T) {
	h := newHarness(t, fakeVMs{})
	arn := h.createImage(t, "img")
	h.clk.Advance(4 * hop)
	if rec, _ := h.do("DELETE", "/2025-09-09/microvm-images/"+arn, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d", rec.Code)
	}
	body := createBody("img")
	delete(body, "name")
	rec, doc := h.do("PUT", "/2025-09-09/microvm-images/"+arn, body)
	if rec.Code != http.StatusBadRequest || doc["message"] != "Cannot update MicroVM image in its current state: DELETING" {
		t.Errorf("status %d message %v", rec.Code, doc["message"])
	}
}

// A run resolved to a version that was draining, or already gone.
func TestRunNeverResolvesADrainingVersion(t *testing.T) {
	clk, is, vs := wiredImages(t)
	img := mustCreate(t, is, "img")
	clk.Advance(10 * time.Second)
	if _, err := is.DeleteVersion(img, "1.0", nil); err != nil {
		t.Fatal(err)
	}
	if vm := runOn(is, vs, ""); vm != nil {
		t.Error("a run with no version launched on draining 1.0")
	}
	if vm := runOn(is, vs, "1.0"); vm != nil {
		t.Error("a run naming 1.0 launched on it while it drains")
	}
	if s := is.Snapshot(img); s.LatestActive != nil {
		t.Errorf("LatestActive %v while its only version drains", *s.LatestActive)
	}
	clk.Advance(10 * time.Second)
	if vm := runOn(is, vs, ""); vm != nil {
		t.Error("a run launched after the version was removed")
	}
}

// Draining the newest version falls back to the next one that built.
func TestLatestActiveFallsBackWhenTheNewestDrains(t *testing.T) {
	clk, is, vs := wiredImages(t)
	img := mustCreate(t, is, "img")
	clk.Advance(10 * time.Second)
	if _, err := is.Update(img, Spec{}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Second)
	if _, err := is.DeleteVersion(img, "2.0", nil); err != nil {
		t.Fatal(err)
	}
	vm := runOn(is, vs, "")
	if vm == nil || vm.ImageVersion != "1.0" {
		t.Fatalf("run after draining 2.0: %+v, want one on 1.0", vm)
	}
}

// A version VMs run cannot be deleted, as an image cannot.
func TestVersionDeleteRefusedWhileVMsRunIt(t *testing.T) {
	h := newHarness(t, fakeVMs{running: true})
	arn := h.createImage(t, "img")
	h.clk.Advance(4 * hop)
	rec, doc := h.do("DELETE", "/2025-09-09/microvm-images/"+arn+"/versions/1.0", nil)
	if rec.Code != http.StatusBadRequest || doc["message"] != "Cannot delete microvm image with running microvms." {
		t.Errorf("status %d message %v", rec.Code, doc["message"])
	}
}

func TestVersionDeleteAsksAboutItsOwnVersion(t *testing.T) {
	clk, is, vs := wiredImages(t)
	img := mustCreate(t, is, "img")
	clk.Advance(10 * time.Second)
	if _, err := is.Update(img, Spec{}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Second)
	if vm := runOn(is, vs, "2.0"); vm == nil {
		t.Fatal("run on 2.0 refused")
	}
	arn := imageARN(region, "img")
	inUse := func(v string) func() bool { return func() bool { return vs.HasRunningVMsOn(region, arn, v) } }
	if _, err := is.DeleteVersion(img, "2.0", inUse("2.0")); err != ErrImageInUse {
		t.Errorf("delete 2.0 under a VM: %v, want ErrImageInUse", err)
	}
	if _, err := is.DeleteVersion(img, "1.0", inUse("1.0")); err != nil {
		t.Errorf("delete 1.0 with no VM on it: %v", err)
	}
}

type capOne struct{}

func (capOne) AllowSnapshotCreate(n int) bool { return n+1 <= 1 }

// An update mints a build, so it counts against the snapshot-create cap.
func TestUpdateCountsAgainstTheSnapshotCap(t *testing.T) {
	clk, is, _ := wiredImages(t)
	is.SnapshotQuota = capOne{}
	a := mustCreate(t, is, "a")
	clk.Advance(10 * time.Second)
	b := mustCreate(t, is, "b")
	clk.Advance(10 * time.Second)
	if _, err := is.Update(a, Spec{}); err != nil {
		t.Fatal(err)
	}
	if _, err := is.Update(b, Spec{}); err != ErrSnapshotQuota {
		t.Fatalf("second update under a cap of one: %v, want ErrSnapshotQuota", err)
	}
	if n := is.BuildsInFlight(region); n != 1 {
		t.Errorf("%d builds in flight under a cap of 1", n)
	}
}
