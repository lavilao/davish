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
// orphaned processes over to us.
const reapFor = 500 * time.Millisecond

var subreaperOnce sync.Once

// ensureSubreaper makes this process the one orphaned descendants are
// reparented to, before PID 1, so that killGroup can collect what it killed.
//
// The proxy is killed as a whole session (see detach), which orphans the
// processes the shell started. Without this they go to PID 1 — in a container
// often a program that never calls wait, `sleep infinity` or a plain shell —
// and stay zombies for ever: the group is gone, but its numbers are never
// freed. Best effort: if the call fails, the signal still kills everything.
func ensureSubreaper() {
	subreaperOnce.Do(func() {
		_, _, _ = syscall.RawSyscall6(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0, 0, 0, 0) //nolint:errcheck,gosec // best effort, see above
	})
}

// killGroup ends every process in the command's group, and reaps the ones the
// kernel reparented to us. The proxy shell leads its own session and group
// (see detach), so one signal reaches everything it started, however deeply
// nested.
func killGroup(cmd *exec.Cmd) {
	leader := cmd.Process.Pid
	syscall.Kill(-leader, syscall.SIGKILL) //nolint:errcheck,gosec // the group may be gone already
	reapSession(leader)
}

// sessionAlive lists the pids still in leader's session, leader excluded: it
// is the exec.Cmd child, which Wait collects.
func sessionAlive(leader int) []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == leader {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// "<pid> (<comm>) <state> <ppid> <pgrp> <session> ...". The command
		// name is bracketed and may hold spaces and brackets of its own, so
		// the fields are read from after the last ')'.
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		if f := strings.Fields(s[i+1:]); len(f) > 3 {
			if sid, err := strconv.Atoi(f[3]); err == nil && sid == leader { // state, ppid, pgrp, session
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

// reapSession collects the killed session's members that came to us, until
// none is listed or reapFor passes. One still listed and not ours to reap is
// one its own parent must collect.
func reapSession(leader int) {
	deadline := time.Now().Add(reapFor)
	for {
		pids := sessionAlive(leader)
		if len(pids) == 0 {
			return
		}
		for _, pid := range pids {
			var ws syscall.WaitStatus
			_, _ = syscall.Wait4(pid, &ws, syscall.WNOHANG, nil) // collects it if it is our dead child
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
