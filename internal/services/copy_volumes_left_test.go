package services

import (
	"context"
	"errors"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// A scale-down whose copy went but whose own volume stayed says so: the copy
// is gone, so nothing else will ever name that volume again.
func TestAScaleDownThatLeavesACopysVolumeSaysWhichOne(t *testing.T) {
	fake := newCopyFake()
	m := NewManager(fake, newScalingCatalog(t), newTestStore(t))
	ctx := context.Background()
	if _, err := m.DeployWith(ctx, "scalable", nil, DeployOptions{Instances: intPtr(3)}); err != nil {
		t.Fatalf("DeployWith error: %v", err)
	}
	fake.copyErr = &runtime.VolumesLeftError{Volumes: []string{"scalable-data-3"}, Errs: []error{errors.New("in use")}}
	dep, err := m.DeployWith(ctx, "scalable", nil, DeployOptions{Instances: intPtr(1)})
	var left *runtime.VolumesLeftError
	if !errors.As(err, &left) || left.Volumes[0] != "scalable-data-3" {
		t.Fatalf("DeployWith = %v, want it to name the volume left on disk", err)
	}
	if dep.Slug != "scalable" {
		t.Fatalf("the deployment went missing from the answer: %+v", dep)
	}
	// Both copies above the new count were removed, not only the first one.
	if got := fake.calls[len(fake.calls)-2:]; got[0] != "remove 3" || got[1] != "remove 2" {
		t.Fatalf("calls end with %v, want remove 3 then remove 2", got)
	}
}

// A removal whose first copy then fails still names the copy volume that stayed.
func TestARemovalThatFailsLaterStillNamesTheVolumesLeft(t *testing.T) {
	fake := newCopyFake()
	m := NewManager(fake, newScalingCatalog(t), newTestStore(t))
	ctx := context.Background()
	if _, err := m.DeployWith(ctx, "scalable", nil, DeployOptions{Instances: intPtr(2)}); err != nil {
		t.Fatalf("DeployWith error: %v", err)
	}
	fake.copyErr = &runtime.VolumesLeftError{Volumes: []string{"scalable-data-2"}, Errs: []error{errors.New("in use")}}
	first := errors.New("engine went away")
	fake.removeErr = first
	err := m.Remove(ctx, "scalable", true, false)
	var left *runtime.VolumesLeftError
	if !errors.Is(err, first) || !errors.As(err, &left) || left.Volumes[0] != "scalable-data-2" {
		t.Fatalf("Remove = %v, want the first copy's error and the volume left on disk", err)
	}
}
