package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

type fakeRestoreProvider struct {
	*fakeProvider
	restoreCalls int
	discardCalls int
	lastSlug     string
	restoreErr   error
}

var _ runtime.RestoreProvider = (*fakeRestoreProvider)(nil)

func (f *fakeRestoreProvider) RestoreRefusal(context.Context, string, catalog.Service) (string, error) {
	return "", nil
}

func (f *fakeRestoreProvider) RestoreState(_ context.Context, h HeldSlug, req runtime.RestoreRequest) (runtime.RestoreResult, error) {
	if err := slughold.Verify(h, req.Spec.Slug); err != nil {
		return runtime.RestoreResult{}, err
	}
	f.restoreCalls++
	f.lastSlug = req.Spec.Slug
	if err := req.Hold(map[string]string{"keeper-data": "nonce"}); err != nil {
		return runtime.RestoreResult{}, err
	}
	if f.restoreErr != nil {
		return runtime.RestoreResult{Left: []string{"keeper-data"}}, f.restoreErr
	}
	if err := req.Release(); err != nil {
		return runtime.RestoreResult{}, err
	}
	return runtime.RestoreResult{
		ContainerID: "cid-keeper",
		Name:        "cashpilot-keeper",
		Image:       "keeper/node:1.0.0",
		Targets:     []string{"/var/lib/keeper"},
		Files:       1,
		Started:     true,
	}, nil
}

func (f *fakeRestoreProvider) DiscardRestore(_ context.Context, h HeldSlug, slug string, _ map[string]string) ([]string, error) {
	if err := slughold.Verify(h, slug); err != nil {
		return nil, err
	}
	f.discardCalls++
	f.lastSlug = slug
	return nil, nil
}

func (f *fakeRestoreProvider) StateFingerprint(context.Context, string, []string) (string, error) {
	return "fp", nil
}

func TestRestoreAndDiscardRestorePassHeldSlug(t *testing.T) {
	_, st := newTestStoreInDir(t)
	fp := &fakeRestoreProvider{fakeProvider: &fakeProvider{}}
	m := NewManager(fp, newRemovalCatalog(t), st)

	res, err := m.Restore(context.Background(), "keeper", map[string]string{"TOKEN": "val"}, map[string][]byte{"keeper": []byte("tar")})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if fp.restoreCalls != 1 || res.ContainerID != "cid-keeper" {
		t.Fatalf("Restore calls=%d res=%+v", fp.restoreCalls, res)
	}

	if err := st.HoldRestore("keeper", map[string]string{"keeper-data": "nonce"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := m.DiscardRestore(context.Background(), "keeper"); err != nil {
		t.Fatalf("DiscardRestore: %v", err)
	}
	if fp.discardCalls != 1 {
		t.Fatalf("DiscardRestore calls=%d, want 1", fp.discardCalls)
	}
	if hold, err := st.RestoreHeld("keeper"); err != nil || hold != nil {
		t.Fatalf("hold after DiscardRestore = %+v, %v; want nil", hold, err)
	}
}

func TestRestoreAndDiscardRestoreRefuseInvalidHeldSlug(t *testing.T) {
	slughold.ReturnRefusalsForTest(t)
	_, st := newTestStoreInDir(t)
	fp := &fakeRestoreProvider{fakeProvider: &fakeProvider{}}
	m := NewManager(fp, newRemovalCatalog(t), st)
	if err := st.HoldRestore("keeper", map[string]string{"keeper-data": "nonce"}, time.Now()); err != nil {
		t.Fatal(err)
	}

	released, rel, err := m.Locks().Lock(context.Background(), "keeper")
	if err != nil {
		t.Fatal(err)
	}
	rel()
	wrong, relWrong, err := m.Locks().Lock(context.Background(), "example")
	if err != nil {
		t.Fatal(err)
	}
	defer relWrong()

	cases := []struct {
		name string
		h    HeldSlug
	}{
		{name: "zero", h: HeldSlug{}},
		{name: "wrong-slug", h: wrong},
		{name: "released", h: released},
		{name: "mint-for-test", h: slughold.MintForTest("keeper")},
	}
	catch := func(fn func() error) (out error) {
		defer func() {
			if r := recover(); r != nil {
				out = r.(error)
			}
		}()
		return fn()
	}
	for _, tc := range cases {
		t.Run("restore/"+tc.name, func(t *testing.T) {
			err := catch(func() error {
				_, e := m.restore(context.Background(), tc.h, "keeper", nil, nil)
				return e
			})
			if !errors.Is(err, slughold.ErrNotHeld) {
				t.Fatalf("restore(%s) = %v, want ErrNotHeld", tc.name, err)
			}
			if fp.restoreCalls != 0 {
				t.Fatalf("restore(%s) called provider despite refusal", tc.name)
			}
		})
		t.Run("discardRestore/"+tc.name, func(t *testing.T) {
			err := catch(func() error {
				return m.discardRestore(context.Background(), tc.h, "keeper")
			})
			if !errors.Is(err, slughold.ErrNotHeld) {
				t.Fatalf("discardRestore(%s) = %v, want ErrNotHeld", tc.name, err)
			}
			if fp.discardCalls != 0 {
				t.Fatalf("discardRestore(%s) called provider despite refusal", tc.name)
			}
		})
	}
}
