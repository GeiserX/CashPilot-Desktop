package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

func catchNotHeld(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	return fn()
}

func badTokensFor(t *testing.T, slug string) []struct {
	name string
	h    slughold.HeldSlug
} {
	t.Helper()
	l := slughold.New("")
	released, rel, err := l.Lock(context.Background(), slug)
	if err != nil {
		t.Fatalf("Lock(%s): %v", slug, err)
	}
	rel()
	return []struct {
		name string
		h    slughold.HeldSlug
	}{
		{name: "zero", h: slughold.HeldSlug{}},
		{name: "wrong-slug", h: slughold.MintForTest("other-service")},
		{name: "released", h: released},
	}
}

func TestDeleteProxiedCopiesOfRemovesOnlyThatService(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.SaveProxiedCopy(slughold.MintForTest("honeygain"), 1, "honeygain", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProxiedCopy(slughold.MintForTest("honeygain"), 2, "honeygain", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProxiedCopy(slughold.MintForTest("repocket"), 1, "repocket", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProxiedCopiesOf(slughold.MintForTest("honeygain"), "honeygain"); err != nil {
		t.Fatalf("DeleteProxiedCopiesOf: %v", err)
	}
	got, err := s.ListProxiedCopies(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Slug != "repocket" || got[0].ProxyID != 1 {
		t.Fatalf("remaining copies = %+v, want only repocket on proxy 1", got)
	}
}

// Every proxied-copy store writer refuses a zero, wrong-slug, or released token
// with slughold.ErrNotHeld and leaves every row untouched.
func TestProxiedCopyWritersRefuseInvalidHeldSlug(t *testing.T) {
	slughold.ReturnRefusalsForTest(t)
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pid, err := s.InsertProxy([]byte(`{"name":"Gate"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProxiedCopy(slughold.MintForTest("honeygain"), pid, "honeygain", []string{"account_risk"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProxiedCopy(slughold.MintForTest("earnap"), pid, "earnap", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProxiedCopyTripped(slughold.MintForTest("earnap"), pid, "earnap"); err != nil {
		t.Fatal(err)
	}

	before, err := s.ListProxiedCopies(0)
	if err != nil {
		t.Fatal(err)
	}

	ops := []struct {
		name string
		slug string
		call func(h slughold.HeldSlug) error
	}{
		{
			name: "SaveProxiedCopy",
			slug: "repocket",
			call: func(h slughold.HeldSlug) error {
				return s.SaveProxiedCopy(h, pid, "repocket", []string{"account_risk"})
			},
		},
		{
			name: "AddProxiedCopy",
			slug: "repocket",
			call: func(h slughold.HeldSlug) error {
				return s.AddProxiedCopy(h, pid, "repocket", []string{"account_risk"})
			},
		},
		{
			name: "SetProxiedCopyOwnerStopped",
			slug: "honeygain",
			call: func(h slughold.HeldSlug) error {
				return s.SetProxiedCopyOwnerStopped(h, pid, "honeygain", true)
			},
		},
		{
			name: "SetProxiedCopyTripped",
			slug: "honeygain",
			call: func(h slughold.HeldSlug) error {
				return s.SetProxiedCopyTripped(h, pid, "honeygain")
			},
		},
		{
			name: "ClearProxiedCopyStops",
			slug: "earnap",
			call: func(h slughold.HeldSlug) error {
				return s.ClearProxiedCopyStops(h, pid, "earnap")
			},
		},
		{
			name: "SetProxiedCopyCapped",
			slug: "honeygain",
			call: func(h slughold.HeldSlug) error {
				return s.SetProxiedCopyCapped(h, pid, "honeygain", true)
			},
		},
		{
			name: "DeleteProxiedCopy",
			slug: "honeygain",
			call: func(h slughold.HeldSlug) error {
				return s.DeleteProxiedCopy(h, pid, "honeygain")
			},
		},
		{
			name: "DeleteProxiedCopiesOf",
			slug: "honeygain",
			call: func(h slughold.HeldSlug) error {
				return s.DeleteProxiedCopiesOf(h, "honeygain")
			},
		},
	}

	for _, op := range ops {
		for _, bad := range badTokensFor(t, op.slug) {
			t.Run(op.name+"/"+bad.name, func(t *testing.T) {
				err := catchNotHeld(func() error { return op.call(bad.h) })
				if !errors.Is(err, slughold.ErrNotHeld) {
					t.Fatalf("%s(%s): err = %v, want slughold.ErrNotHeld", op.name, bad.name, err)
				}
				after, listErr := s.ListProxiedCopies(0)
				if listErr != nil {
					t.Fatal(listErr)
				}
				if !reflect.DeepEqual(after, before) {
					t.Fatalf("%s(%s) modified proxied_copies: got %+v, want %+v", op.name, bad.name, after, before)
				}
			})
		}
	}
}
