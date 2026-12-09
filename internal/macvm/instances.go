package macvm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
// stopSettle is how long any stop waits for them before it returns, and
// stopWait how much longer a restart waits for every copy to end. Each read
// of the process table and the open files is bounded by readLimit.
var (
	copiesWait = 30 * time.Second
	stopSettle = 45 * time.Second
	stopWait   = 30 * time.Second
	copiesPoll = 2 * time.Second
	readLimit  = time.Minute
)

// errTwoCopies means a copy of the VM that Tart does not list still runs, so a
// start would run a second copy from the same disk.
var errTwoCopies = errors.New("a copy of the Secure VM that Tart does not list still runs")

// copiesError is errTwoCopies with the processes it found.
type copiesError struct{ pids []int }

func (e copiesError) Error() string {
	return fmt.Sprintf("Tart says the Secure VM is not running, but process %s still runs it or holds its disk open. A start now could run two copies from the same disk, so CashPilotClub did not start it. It starts the VM once those processes are gone", joinPIDs(e.pids))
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

// vmState asks Tart and the process table. A failed read is an error, so the
// caller never takes it for "nothing runs"; a VM that Tart lists runs
// whatever the process table says.
func (d *Daemon) vmState(ctx context.Context, inst Install) (vmState, error) {
	var s vmState
	listed, err := d.tartListed(ctx, inst)
	if err != nil {
		return s, err
	}
	s.Listed = listed
	s.PIDs, err = d.copies(ctx)
	if s.Listed {
		return s, nil
	}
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
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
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
	// -w drops warnings, +c 0 keeps whole command names, and -F gives one
	// field per line: p<pid>, c<command> and n<name>.
	of, err := d.R.Run(ctx, "/usr/sbin/lsof", "-nP", "-w", "+c", "0", "-Fpcn")
	if err != nil {
		return nil, fmt.Errorf("could not list the open files: %w", err)
	}
	if !strings.HasPrefix(of, "p") {
		return nil, errors.New("could not list the open files: lsof printed no process")
	}
	for pid, pf := range OpenFiles(of) {
		for _, p := range pf.Names {
			if strings.HasSuffix(p, diskSuffix) {
				found[pid] = true
			}
		}
		// lsof prints a note instead of a name when it cannot read a
		// file. For a process that can run a VM, that file may be the disk.
		if !found[pid] && mayHoldVM(pf.Cmd) && slices.ContainsFunc(pf.Names, unreadName) {
			return nil, fmt.Errorf("could not read the open files of process %d (%s)", pid, pf.Cmd)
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

// ProcFiles is one process in `lsof -Fpcn`: its command and open file names.
type ProcFiles struct {
	Cmd   string
	Names []string
}

// OpenFiles parses `lsof -Fpcn` by PID.
func OpenFiles(out string) map[int]ProcFiles {
	m := map[int]ProcFiles{}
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
			m[pid] = ProcFiles{}
		case 'c':
			if pid >= 0 {
				pf := m[pid]
				pf.Cmd = line[1:]
				m[pid] = pf
			}
		case 'n':
			if pid >= 0 {
				pf := m[pid]
				pf.Names = append(pf.Names, line[1:])
				m[pid] = pf
			}
		}
	}
	return m
}

// mayHoldVM is whether a command can hold a VM's disk: Tart, or
// Virtualization's XPC service.
func mayHoldVM(cmd string) bool {
	return cmd == "tart" || strings.Contains(cmd, "Virtualization")
}

// unreadName is a note lsof prints instead of a file name it could not read.
// A path is a name, whatever it holds.
func unreadName(n string) bool {
	if strings.HasPrefix(n, "/") {
		return false
	}
	return strings.Contains(n, "info error") || strings.Contains(n, "no more information") || strings.Contains(n, "can't")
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

// retryAfterCopies is for a start that copies Tart does not list refused. It
// reads the copies again: while they run it names the ones now running, and
// once they are gone (the owner stopped them) it returns true, so the daemon
// starts the VM. It never stops them itself.
func (d *Daemon) retryAfterCopies(ctx context.Context) bool {
	inst, err := d.loadInstall()
	if err != nil {
		return false
	}
	s, err := d.vmState(ctx, inst)
	if err != nil {
		return false
	}
	if s.Listed || len(s.PIDs) == 0 {
		d.logf("the other copy of %s is gone; starting it again", VMName)
		return true
	}
	d.startErr = copiesError{pids: s.PIDs}
	return false
}
