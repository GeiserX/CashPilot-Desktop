package store

import (
	"errors"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// Item 6. A proxy a copy runs through is never deleted, and a copy is never
// recorded through a proxy already deleted: the check and the write are one
// statement each, so two Desktop processes never split them.
func TestAProxyAndItsCopiesAreCheckedWhereTheyAreWritten(t *testing.T) {
	s := openTestStore(t)
	id, err := s.InsertProxy([]byte(`{"name":"Gate"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddProxiedCopy(slughold.MintForTest("example"), id, "example", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProxy(id); !errors.Is(err, ErrProxyInUse) {
		t.Fatalf("DeleteProxy = %v, want ErrProxyInUse", err)
	}
	if copies, err := s.ListProxiedCopies(id); err != nil || len(copies) != 1 {
		t.Fatalf("the copy's record: %+v, %v", copies, err)
	}
	if err := s.DeleteProxiedCopy(slughold.MintForTest("example"), id, "example"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProxy(id); err != nil {
		t.Fatalf("DeleteProxy of an unused proxy = %v", err)
	}
	if err := s.AddProxiedCopy(slughold.MintForTest("example"), id, "example", nil); !errors.Is(err, ErrProxyNotFound) {
		t.Fatalf("AddProxiedCopy through a deleted proxy = %v, want ErrProxyNotFound", err)
	}
	if copies, err := s.ListProxiedCopies(id); err != nil || len(copies) != 0 {
		t.Fatalf("a record through a deleted proxy: %+v, %v", copies, err)
	}
	if err := s.DeleteProxy(id); !errors.Is(err, ErrProxyNotFound) {
		t.Fatalf("DeleteProxy of a deleted proxy = %v, want ErrProxyNotFound", err)
	}
}
