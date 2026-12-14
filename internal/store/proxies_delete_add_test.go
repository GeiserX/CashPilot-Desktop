package store

import (
	"errors"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// DeleteProxy keeps a proxy a copy record names, and tells it from one that
// is gone; AddProxiedCopy refuses a proxy that is gone.
func TestDeleteProxyAndAddProxiedCopyTellInUseFromGone(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.InsertProxy([]byte(`{"name":"Gate"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddProxiedCopy(slughold.MintForTest("example"), id, "example", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProxy(id); !errors.Is(err, ErrProxyInUse) {
		t.Fatalf("a proxy a copy runs through = %v, want ErrProxyInUse", err)
	}
	if _, found, _ := s.GetProxy(id); !found {
		t.Fatal("a proxy in use was deleted")
	}
	if err := s.DeleteProxy(id + 99); !errors.Is(err, ErrProxyNotFound) {
		t.Fatalf("a proxy that is gone = %v, want ErrProxyNotFound", err)
	}
	if err := s.AddProxiedCopy(slughold.MintForTest("example"), id+99, "example", nil); !errors.Is(err, ErrProxyNotFound) {
		t.Fatalf("a copy through a proxy that is gone = %v, want ErrProxyNotFound", err)
	}
	if copies, _ := s.ListProxiedCopies(id + 99); len(copies) != 0 {
		t.Fatalf("a record was written for a proxy that is gone: %+v", copies)
	}
	if err := s.DeleteProxiedCopy(slughold.MintForTest("example"), id, "example"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProxy(id); err != nil {
		t.Fatalf("a proxy no copy names = %v", err)
	}
}
