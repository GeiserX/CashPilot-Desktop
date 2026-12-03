package macvm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Tart decides "running" from a lock on the VM's config.json. When the volume
// that holds TART_HOME is mounted again under a running VM, the old Tart keeps
// its lock and its open disk on the old mount, and Tart then says the VM is
// not running. A start from that answer runs a second copy from the same
// disk. So the daemon also looks for the processes themselves.

// copiesWait is how long a start waits for copies that Tart no longer lists
// to go away (Virtualization's XPC service can outlive `tart stop` briefly).
// stopWait is how long a restart waits for every copy to end after a stop,
// and stopSettle how long any stop waits for them before it returns.
var (
	copiesWait = 30 * time.Second
	stopWait   = 2 * time.Minute
	stopSettle = 15 * time.Second
	copiesPoll = 2 * time.Second
)

// errTwoCopies means a copy of the VM that Tart does not list still runs, so a
// start would run a second copy from the same disk.
var errTwoCopies = errors.New("a copy of the Secure VM that Tart does not list still runs")

// copiesError is errTwoCopies with the processes it found.
type copiesError struct{ pids []int }

func (e copiesError) Error() string {
	return fmt.Sprintf("another copy of the Secure VM still runs (process %s), though Tart says it is not running. A second start would run two copies from the same disk, so CashPilot did not start it. Stop the old copy, or restart the Mac", joinPIDs(e.pids))
}

func (e copiesError) Unwrap() error { return errTwoCopies }

func joinPIDs(pids []int) string {
	s := make([]string, len(pids))
	for i, p := range pids {
		s[i] = strconv.Itoa(p)
	}
	return strings.Join(s, ", ")
}

// vmState is what the daemon knows about the VM's copies: whether Tart lists
// it as running, and the processes that run it or hold its disk open.
type vmState struct {
	Listed bool
	PIDs   []int
}

// Any is whether some copy of the VM runs.
func (s vmState) Any() bool { return s.Listed || len(s.PIDs) > 0 }

// vmState asks Tart and the process table. Any failed read is an error: the
// caller must not take it for "nothing runs".
func (d *Daemon) vmState(ctx context.Context, inst Install) (vmState, error) {
	var s vmState
	listed, err := d.tartListed(ctx, inst)
	if err != nil {
		return s, err
	}
	s.Listed = listed
	s.PIDs, err = d.copies(ctx)
	return s, err
}

// diskSuffix is how a path to the VM's disk ends, wherever TART_HOME is
// mounted: a stale mount keeps the same relative path.
var diskSuffix = "/" + filepath.Join("vms", VMName, "disk.img")

// copies lists the processes that run the VM: a `tart run CashPilot-VM` (any
// Tart path, any wrapper), or any process, such as Virtualization's XPC
// service that launchd adopts, that holds a file ending in
// vms/CashPilot-VM/disk.img open. The path is matched by its end, not by
// device and inode, so a file open on an old mount of the volume counts too.
func (d *Daemon) copies(ctx context.Context) ([]int, error) {
	found := map[int]bool{}
	ps, err := d.R.Run(ctx, "/bin/ps", "-axww", "-o", "pid=,args=")
	if err != nil {
		return nil, fmt.Errorf("could not list the processes: %w", err)
	}
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		if TartRunsVM(f[1:]) {
			found[pid] = true
		}
	}
	// -w drops warnings, -F gives one field per line: p<pid> and n<name>.
	of, err := d.R.Run(ctx, "/usr/sbin/lsof", "-nP", "-w", "-Fpn")
	if err != nil {
		return nil, fmt.Errorf("could not list the open files: %w", err)
	}
	if !strings.HasPrefix(of, "p") {
		return nil, errors.New("could not list the open files: lsof printed no process")
	}
	for pid, path := range OpenFiles(of) {
		for _, p := range path {
			if strings.HasSuffix(p, diskSuffix) {
				found[pid] = true
			}
		}
	}
	delete(found, os.Getpid())
	out := make([]int, 0, len(found))
	for p := range found {
		out = append(out, p)
	}
	sort.Ints(out)
	return out, nil
}

// TartRunsVM is whether a command line's fields hold `tart run`, with the VM's
// name after it. Tart's path may hold spaces, so only its last element counts.
func TartRunsVM(f []string) bool {
	for i := 0; i+1 < len(f); i++ {
		if filepath.Base(f[i]) != "tart" || f[i+1] != "run" {
			continue
		}
		for _, a := range f[i+2:] {
			if a == VMName {
				return true
			}
		}
	}
	return false
}

// OpenFiles parses `lsof -Fpn`: each process's open file names by PID.
func OpenFiles(out string) map[int][]string {
	m := map[int][]string{}
	pid := -1
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			p, err := strconv.Atoi(line[1:])
			if err != nil {
				pid = -1
				continue
			}
			pid = p
		case 'n':
			if pid >= 0 {
				m[pid] = append(m[pid], line[1:])
			}
		}
	}
	return m
}

// waitCopies waits up to limit for every copy that Tart does not list to go.
// It returns the last state it read.
func (d *Daemon) waitCopies(ctx context.Context, inst Install, limit time.Duration) (vmState, error) {
	deadline := d.now().Add(limit)
	for {
		s, err := d.vmState(ctx, inst)
		if err != nil || !s.Any() || s.Listed || !d.now().Before(deadline) {
			return s, err
		}
		if err := sleep(ctx, copiesPoll); err != nil {
			return s, err
		}
	}
}

// waitStopped waits up to limit for every copy, listed or not, to go.
func (d *Daemon) waitStopped(ctx context.Context, inst Install, limit time.Duration) (vmState, error) {
	deadline := d.now().Add(limit)
	for {
		s, err := d.vmState(ctx, inst)
		if err != nil || !s.Any() || !d.now().Before(deadline) {
			return s, err
		}
		if err := sleep(ctx, copiesPoll); err != nil {
			return s, err
		}
	}
}
