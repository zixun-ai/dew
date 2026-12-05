package execx

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"unsafe"
)

// ErrInterrupted reports that the user pressed Ctrl-C while a command owned the terminal.
// The SIGINT then reaches only the command's process group, not dew, so Run reports it.
var ErrInterrupted = errors.New("interrupted from the terminal")

// Commands run in their own process group so a timeout can kill the whole tree. A
// background group, though, is stopped by SIGTTIN when it reads the terminal, which is
// exactly what sudo does to ask for a password. So when stdin is the terminal and dew
// owns it, Run hands the terminal to the command's group (SysProcAttr.Foreground) and
// takes it back afterwards. Ctrl-C then goes to the command, which exits; Run kills
// anything left in its group and returns ErrInterrupted.

// foregroundTTY returns stdin's descriptor when it is a terminal whose foreground
// process group is dew's own, or -1 (not a terminal, or dew runs in the background).
func foregroundTTY(stdin io.Reader) int {
	f, ok := stdin.(*os.File)
	if !ok || f == nil {
		return -1
	}
	fd := int(f.Fd())
	var pgrp int32
	if ioctlPgrp(fd, syscall.TIOCGPGRP, &pgrp) != nil || int(pgrp) != syscall.Getpgrp() {
		return -1
	}
	return fd
}

var ignoreSIGTTOU sync.Once

// reclaimTerminal makes dew's process group the foreground group again. A background
// group may only do that while SIGTTOU is ignored.
func reclaimTerminal(fd int) {
	ignoreSIGTTOU.Do(func() { signal.Ignore(syscall.SIGTTOU) })
	pgrp := int32(syscall.Getpgrp())
	_ = ioctlPgrp(fd, syscall.TIOCSPGRP, &pgrp)
}

func ioctlPgrp(fd int, req uint, pgrp *int32) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(req), uintptr(unsafe.Pointer(pgrp))); e != 0 {
		return e
	}
	return nil
}

// interruptedFromTerminal reports whether the command died of the terminal's Ctrl-C.
func interruptedFromTerminal(ps *os.ProcessState) bool {
	if ps == nil {
		return false
	}
	ws, ok := ps.Sys().(syscall.WaitStatus)
	return ok && ((ws.Signaled() && ws.Signal() == syscall.SIGINT) || (ws.Exited() && ws.ExitStatus() == 130))
}
