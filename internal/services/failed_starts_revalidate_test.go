package services

import (
	"context"
	"errors"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// flakyRereadProvider fails the re-read under the lock (the second
// FailedStarts call of a pass) on the calls listed in failOn.
type flakyRereadProvider struct {
	*failedStartProvider
	calls  int
	failOn map[int]bool
}

func (f *flakyRereadProvider) FailedStarts(ctx context.Context) ([]runtime.FailedStart, error) {
	f.calls++
	if f.failOn[f.calls] {
		return nil, errors.New("inspect failed")
	}
	return f.failedStartProvider.FailedStarts(ctx)
}

// A pass whose re-read under the lock fails never reached the start, so it
// uses up no retry interval: the next pass, at the same moment, tries it.
func TestStartFailedStartsAFailedRereadUsesNoInterval(t *testing.T) {
	withStartRetryClock(t)
	inner := &failedStartProvider{fakeProvider: &fakeProvider{}, failed: []runtime.FailedStart{
		{ID: "a", Name: "cashpilot-example", Slug: "example", Instance: 1, Error: goferError},
	}}
	p := &flakyRereadProvider{failedStartProvider: inner, failOn: map[int]bool{2: true}}
	m := NewManager(p, newTestCatalog(t), newTestStore(t))
	ctx := context.Background()
	if got := m.StartFailedStarts(ctx); len(got) != 0 || len(inner.starts) != 0 {
		t.Fatalf("setup: the failed re-read still started: %v %v", got, inner.starts)
	}
	if got := m.StartFailedStarts(ctx); len(got) != 1 || len(inner.starts) != 1 {
		t.Fatalf("a failed re-read used up the retry interval: started=%v starts=%v", got, inner.starts)
	}
}
