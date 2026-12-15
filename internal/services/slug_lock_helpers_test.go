package services

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// runQueued runs op in the background and returns once op waits for a
// slug's lock, or has returned already. Either way the caller goes on
// knowing op will not run past the lock while another holder keeps it.
// done closes when op returns; the caller waits for it.
func runQueued(t *testing.T, op func()) (done <-chan struct{}) {
	t.Helper()
	waiting := make(chan struct{}, 1)
	t.Cleanup(SetLockWaitedForTest(func(string) {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}))
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		op()
	}()
	select {
	case <-waiting:
	case <-finished:
	}
	return finished
}

// runWaiting is runQueued, and waited reports whether op waited for a slug's
// lock: the hook saw it, not a clock.
func runWaiting(t *testing.T, op func()) (done <-chan struct{}, waited func() bool) {
	t.Helper()
	var saw atomic.Bool
	waiting := make(chan struct{}, 1)
	t.Cleanup(SetLockWaitedForTest(func(string) {
		saw.Store(true)
		select {
		case waiting <- struct{}{}:
		default:
		}
	}))
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		op()
	}()
	select {
	case <-waiting:
	case <-finished:
	}
	return finished, saw.Load
}

// otherProcessEnv names the change TestOtherProcess makes, and the data
// folder it makes it in.
const otherProcessEnv, otherDirEnv = "CASHPILOT_TEST_OTHER_PROCESS", "CASHPILOT_TEST_OTHER_DIR"

// inOtherProcess starts this test binary again as another Desktop process on
// dir, which makes the change op (TestOtherProcess) and exits. It returns
// once that process waits for a slug's lock, or has exited. done closes when
// it exits, and err is then what the change answered.
func inOtherProcess(t *testing.T, dir, op string) (done <-chan struct{}, err *error) {
	t.Helper()
	// The keychain is this process's mock, so the other one reads the
	// credential key from the file it falls back to.
	key, kerr := config.MasterKey(filepath.Dir(dir))
	if kerr != nil {
		t.Fatal(kerr)
	}
	if kerr := os.WriteFile(filepath.Join(filepath.Dir(dir), ".credential_key"), []byte(base64.StdEncoding.EncodeToString(key)), 0o600); kerr != nil {
		t.Fatal(kerr)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestOtherProcess$", "-test.count=1")
	cmd.Env = append(os.Environ(), otherProcessEnv+"="+op, otherDirEnv+"="+dir)
	out, perr := cmd.StdoutPipe()
	if perr != nil {
		t.Fatal(perr)
	}
	cmd.Stderr = os.Stderr
	if perr := cmd.Start(); perr != nil {
		t.Fatal(perr)
	}
	waiting := make(chan struct{}, 1)
	finished := make(chan struct{})
	result := new(error)
	*result = fmt.Errorf("the other process said nothing")
	go func() {
		defer close(finished)
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			line := lines.Text()
			switch {
			case line == "WAITING":
				waiting <- struct{}{}
			case strings.HasPrefix(line, "DONE "):
				if rest := strings.TrimPrefix(line, "DONE "); rest == "ok" {
					*result = nil
				} else {
					*result = fmt.Errorf("%s", rest)
				}
			}
		}
		_ = cmd.Wait()
	}()
	select {
	case <-waiting:
	case <-finished:
	}
	return finished, result
}

// TestOtherProcess is the other Desktop process of inOtherProcess. It says
// WAITING when the change waits for a lock, then DONE and the result.
func TestOtherProcess(t *testing.T) {
	op := os.Getenv(otherProcessEnv)
	if op == "" {
		t.Skip("run by inOtherProcess only")
	}
	SetLockWaitedForTest(func(string) { fmt.Println("WAITING") })
	runtime.TunnelReadyTimeout = 2 * time.Second
	detectOwnIP = func(context.Context) string { return "192.0.2.1" }
	st, err := store.Open(os.Getenv(otherDirEnv))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), st)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	kind, arg, _ := strings.Cut(op, ":")
	switch kind {
	case "lock":
		var release func()
		if release, err = m.lockDeploy(arg); err == nil {
			release()
		}
	case "add-proxied":
		id, _ := strconv.ParseInt(arg, 10, 64)
		_, err = m.DeployProxied(ctx, "example", id)
	default:
		err = fmt.Errorf("no such change %q", op)
	}
	if err != nil {
		fmt.Println("DONE " + strings.ReplaceAll(err.Error(), "\n", " "))
		return
	}
	fmt.Println("DONE ok")
}

// mustLock takes slug's lock on m, failing the test when it cannot.
func mustLock(t *testing.T, m *Manager, slug string) func() {
	t.Helper()
	release, err := m.lockDeploy(slug)
	if err != nil {
		t.Fatal(err)
	}
	return release
}

// lockDeploy takes slug's lock on m, waiting with no deadline, for the tests
// that only need the lock held.
func (m *Manager) lockDeploy(slug string) (func(), error) {
	_, release, err := m.lockSlug(context.Background(), slug)
	return release, err
}
