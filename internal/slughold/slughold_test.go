package slughold

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mustLock(t *testing.T, l *Locker, slug string) (HeldSlug, func()) {
	t.Helper()
	h, release, err := l.Lock(context.Background(), slug)
	if err != nil {
		t.Fatalf("Lock(%s): %v", slug, err)
	}
	return h, release
}

// checkErr runs Check, which panics in a test binary on a bad token, and
// returns the error it carries.
func checkErr(l *Locker, h HeldSlug, slug string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = r.(error)
		}
	}()
	return l.Check(h, slug)
}

func TestATokenProvesItsLockUntilReleased(t *testing.T) {
	l := New(t.TempDir())
	h, release := mustLock(t, l, "example")
	if h.Slug() != "example" {
		t.Fatalf("Slug = %q", h.Slug())
	}
	if err := checkErr(l, h, "example"); err != nil {
		t.Fatalf("a held token was refused: %v", err)
	}
	if err := checkErr(l, h, "other"); !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), "example's") {
		t.Fatalf("a token of another service = %v", err)
	}
	if err := checkErr(New(""), h, "example"); !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), "another Locker") {
		t.Fatalf("a token of another Locker = %v", err)
	}
	release()
	release() // a second release is a no-op
	if err := checkErr(l, h, "example"); !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), "released") {
		t.Fatalf("a released token = %v", err)
	}
	var zero HeldSlug
	if zero.Slug() != "" {
		t.Fatal("the zero token names a service")
	}
	if err := checkErr(l, zero, "example"); !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), "no lock was taken") {
		t.Fatalf("the zero token = %v", err)
	}
}

// Busy is a holder, in this process (the slot) or another one (the file).
func TestTryLockIsBusyWhileAnotherHolderKeepsIt(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	_, release := mustLock(t, l, "example")
	if _, _, err := l.TryLock("example"); !Busy(err) {
		t.Fatalf("same Locker: %v, want ErrBusy", err)
	}
	other := New(dir) // another process's Locker of the same folder
	if _, _, err := other.TryLock("example"); !Busy(err) {
		t.Fatalf("another Locker of the folder: %v, want ErrBusy", err)
	}
	release()
	h, rel2, err := other.TryLock("example")
	if err != nil || h.Slug() != "example" {
		t.Fatalf("after the release: %v", err)
	}
	rel2()
	if Busy(nil) || Busy(ErrLock) {
		t.Fatal("Busy is true for no error or a failed lock")
	}
}

// A lock whose file cannot be made fails with ErrLock, not ErrBusy, and holds
// nothing: the slot is free again.
func TestALockThatCannotBeMadeIsErrLock(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "locks")
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // a file where the folder goes
		t.Fatal(err)
	}
	l := New(dir)
	for name, take := range map[string]func() error{
		"TryLock": func() error { _, _, err := l.TryLock("example"); return err },
		"Lock":    func() error { _, _, err := l.Lock(context.Background(), "example"); return err },
	} {
		err := take()
		if !errors.Is(err, ErrLock) || Busy(err) {
			t.Fatalf("%s = %v, want ErrLock", name, err)
		}
	}
	// The slot was given back: New("") over the same slug name is unaffected,
	// and this Locker's slot takes again once the folder exists.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, release := mustLock(t, l, "example")
	release()
}

// A wait ends with its context, holding nothing, whether it waits on this
// process's slot or on another process's file lock.
func TestAWaitEndsWithItsContext(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	_, release := mustLock(t, l, "example")
	defer release()
	var waitedFor []string
	t.Cleanup(SetWaitedForTest(func(slug string) { waitedFor = append(waitedFor, slug) }))

	for name, locker := range map[string]*Locker{"slot": l, "file": New(dir)} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, _, err := locker.Lock(ctx, "example")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrLock) {
			t.Fatalf("%s: %v, want the context's end", name, err)
		}
	}
	if len(waitedFor) != 2 || waitedFor[0] != "example" {
		t.Fatalf("waited = %v, want two waits for example", waitedFor)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := New("").Lock(ctx, "free"); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended context = %v", err)
	}
}

// A waiter gets the lock once its holder releases it.
func TestAWaiterGetsTheLockOnRelease(t *testing.T) {
	dir := t.TempDir()
	for name, waiter := range map[string]func(l *Locker) *Locker{
		"slot": func(l *Locker) *Locker { return l },
		"file": func(*Locker) *Locker { return New(dir) },
	} {
		l := New(dir)
		_, release := mustLock(t, l, "example")
		waiting := make(chan struct{}, 1)
		restore := SetWaitedForTest(func(string) {
			select {
			case waiting <- struct{}{}:
			default:
			}
		})
		got := make(chan error, 1)
		w := waiter(l)
		go func() {
			_, rel, err := w.Lock(context.Background(), "example")
			if err == nil {
				rel()
			}
			got <- err
		}()
		select {
		case <-waiting:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the waiter never waited", name)
		}
		release()
		select {
		case err := <-got:
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the waiter never got the lock", name)
		}
		restore()
	}
}

// LockAll takes each lock once, in sorted order, and a failure releases the
// ones it took.
func TestLockAllTakesAllOrNone(t *testing.T) {
	dir := t.TempDir()
	l := New(dir)
	held, release, err := l.LockAll(context.Background(), []string{"b", "a", "b"})
	if err != nil || len(held) != 2 || held["a"].Slug() != "a" || held["b"].Slug() != "b" {
		t.Fatalf("LockAll = %v %v", held, err)
	}
	release()
	// Release it again: Windows cannot delete the temp folder while a lock file is open.
	if _, rel, err := l.TryLock("a"); err != nil {
		t.Fatalf("a stayed held after the release: %v", err)
	} else {
		rel()
	}

	l2 := New(dir)
	_, relC, _ := l2.TryLock("c")
	defer relC()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	held, release, err = New(dir).LockAll(ctx, []string{"c", "a2"})
	release()
	if err == nil || held != nil {
		t.Fatalf("LockAll with c held = %v %v", held, err)
	}
	if _, rel, err := New(dir).TryLock("a2"); err != nil {
		t.Fatalf("a2 stayed held after LockAll failed: %v", err)
	} else {
		rel()
	}
}

func TestPathKeepsTwoSlugsApart(t *testing.T) {
	if New("").Path("example") != "" {
		t.Fatal("a Locker with no folder has a lock file")
	}
	l := New("/locks")
	cases := map[string]string{
		"example":  "example.lock",
		"x-41":     "x-" + "782d3431" + ".lock",
		"Example":  "x-" + "4578616d706c65" + ".lock",
		"a/b":      "x-" + "612f62" + ".lock",
		"custom-1": "custom-1.lock",
	}
	for slug, want := range cases {
		if got := filepath.Base(l.Path(slug)); got != want {
			t.Errorf("Path(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestMintForTestAndForDataDir(t *testing.T) {
	h := MintForTest("example")
	if h.Slug() != "example" {
		t.Fatalf("MintForTest.Slug = %q, want example", h.Slug())
	}
	if err := Verify(h, "example"); err != nil {
		t.Fatalf("Verify(MintForTest) = %v, want nil", err)
	}
	var verifyOtherErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				verifyOtherErr = r.(error)
			}
		}()
		verifyOtherErr = Verify(h, "other")
	}()
	if !errors.Is(verifyOtherErr, ErrNotHeld) || !strings.Contains(verifyOtherErr.Error(), "example's") {
		t.Fatalf("Verify(MintForTest(example), other) = %v, want ErrNotHeld naming example", verifyOtherErr)
	}
	// Check requires a token minted by its own Locker, never MintForTest.
	dataDir := t.TempDir()
	l := ForDataDir(dataDir)
	wantPath := filepath.Join(dataDir, "locks", "example.lock")
	if got := l.Path("example"); got != wantPath {
		t.Fatalf("ForDataDir.Path = %q, want %q", got, wantPath)
	}
	if err := checkErr(l, h, "example"); !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), "another Locker") {
		t.Fatalf("Locker.Check(MintForTest) = %v, want ErrNotHeld from another Locker", err)
	}
	// Two ForDataDir lockers on the same dataDir share the lock file.
	_, release := mustLock(t, l, "example")
	defer release()
	if _, _, err := ForDataDir(dataDir).TryLock("example"); !Busy(err) {
		t.Fatalf("second ForDataDir TryLock while held = %v, want ErrBusy", err)
	}
}

// A test that misuses a token still panics: only a test that asks for it gets
// the refusal back as an error, and only until it ends.
func TestARefusalPanicsUnlessTheTestAsksForTheError(t *testing.T) {
	h := MintForTest("example")
	panics := func() (err error, panicked bool) {
		defer func() {
			if r := recover(); r != nil {
				err, panicked = r.(error), true
			}
		}()
		return Verify(h, "other"), false
	}
	if err, panicked := panics(); !panicked || !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Verify with another service's token = %v, panicked %v; want an ErrNotHeld panic", err, panicked)
	}
	t.Run("asked", func(t *testing.T) {
		ReturnRefusalsForTest(t)
		if err, panicked := panics(); panicked || !errors.Is(err, ErrNotHeld) {
			t.Fatalf("Verify after ReturnRefusalsForTest = %v, panicked %v; want the ErrNotHeld returned", err, panicked)
		}
		if err := ForDataDir(t.TempDir()).Check(h, "example"); !errors.Is(err, ErrNotHeld) {
			t.Fatalf("Check after ReturnRefusalsForTest = %v, want ErrNotHeld", err)
		}
	})
	if err, panicked := panics(); !panicked || !errors.Is(err, ErrNotHeld) {
		t.Fatalf("Verify after the asking test ended = %v, panicked %v; want the panic back", err, panicked)
	}
}
