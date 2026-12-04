//go:build linux

package conn

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// prSetChildSubreaper is PR_SET_CHILD_SUBREAPER from <linux/prctl.h>.
const prSetChildSubreaper = 36

// reapFor is how long reapSession keeps collecting what a killed proxy left.
// The signal does the work at once; this only covers the kernel handing the
// orphaned processes over to us and their entries going away.
const reapFor = 500 * time.Millisecond

var subreaperOnce sync.Once

// ensureSubreaper makes this process the one orphaned descendants are
// reparented to, before PID 1.
//
// A proxy command is killed as a whole session (see detach and killGroup), so
// the processes the shell started lose their parent at that same moment.
// Without this they go to PID 1, which in a container is often a program that
// never calls wait — `sleep infinity`, a plain shell — and the dead process
// stays a zombie for ever: the group is gone but its numbers are never freed.
// As their subreaper we can collect them here. Set once, before any proxy
// starts; if the call fails nothing changes but the old behaviour (the group
// signal still kills everything).
func ensureSubreaper() {
	subreaperOnce.Do(func() {
		_, _, _ = syscall.RawSyscall6(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0, 0, 0, 0) //nolint:errcheck,gosec // best effort, see above
	})
}

// killGroup ends every process in the command's group, and collects the ones
// the kernel reparented to us.
//
// The proxy shell leads its own session and group (see detach), so one signal
// reaches everything it started, however deeply nested. What it started is
// orphaned by that signal, so ensureSubreaper must have made us their
// subreaper for the dead ones to be reapable; reapSession then waits for the
// entries to go, so once Close returns no number of the group is still taken.
func killGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	leader := cmd.Process.Pid
	_ = syscall.Kill(-leader, syscall.SIGKILL) //nolint:errcheck,gosec // the group may be gone already
	reapSession(leader)
}

// sessionAlive lists the pids still in the session leader started, leader
// itself excluded (it is an exec.Cmd child, collected by Wait).
func sessionAlive(leader int) []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	want := strconv.Itoa(leader)
	pids := make([]int, 0, 4)
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == leader {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat") //nolint:gosec // a pid from /proc
		if err != nil {
			continue
		}
		// "<pid> (<comm>) <state> <ppid> <pgrp> <session> ...". The command
		// name is in brackets and may hold spaces and brackets of its own,
		// so the fields are read from after the last ')'.
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < 4 {
			continue
		}
		if f[3] == want { // state, ppid, pgrp, session
			pids = append(pids, pid)
		}
	}
	return pids
}

// reapSession collects what is left of the killed session, reaping the
// processes that came to us and signalling again anything still running,
// until none is listed or the deadline passes.
func reapSession(leader int) {
	deadline := time.Now().Add(reapFor)
	for {
		pids := sessionAlive(leader)
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids {
			var ws syscall.WaitStatus
			// WNOHANG: a child of ours that has ended is collected here, and
			// its entry goes with it. A process still running, or one its own
			// parent must reap, answers 0 or an error; it is signalled again.
			if _, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil); err != nil {
				_ = syscall.Kill(pid, syscall.SIGKILL) //nolint:errcheck,gosec // already dying
			}
		}
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
