//go:build unix

package getlistener

import (
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// activationEnvKeys is the LISTEN_* trio clearSystemdActivationEnv drops.
var activationEnvKeys = []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"}

// setSelfActivationEnv points activation at this process (optional FDNAMES).
func setSelfActivationEnv(t *testing.T, fds, fdNames string) {
	t.Helper()
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("LISTEN_FDS", fds)
	if fdNames != "" {
		t.Setenv("LISTEN_FDNAMES", fdNames)
	}
}

func assertActivationEnvEmpty(t *testing.T) {
	t.Helper()
	for _, key := range activationEnvKeys {
		if got := os.Getenv(key); got != "" {
			t.Errorf("%s still set to %q after successful claim", key, got)
		}
	}
}

func assertActivationEnvSet(t *testing.T) {
	t.Helper()
	for _, key := range activationEnvKeys {
		if got := os.Getenv(key); got == "" {
			t.Errorf("%s cleared by parseSystemdListenFD; want preserved until listen succeeds", key)
		}
	}
}

func assertUnsupportedActivation(t *testing.T, fd int, err error) {
	t.Helper()
	if fd != 0 {
		t.Errorf("fd = %d, want 0", fd)
	}
	if !errors.Is(err, ErrUnsupportedCase) {
		t.Fatalf("err = %v, want ErrUnsupportedCase", err)
	}
}

func TestGetSystemdSocketFD_ClearsActivationEnv(t *testing.T) {
	setSelfActivationEnv(t, "1", "app.socket")

	fd, err := GetSystemdSocketFD()
	if err != nil {
		t.Fatalf("GetSystemdSocketFD: %v", err)
	}
	if fd != 3 {
		t.Errorf("fd = %d, want 3", fd)
	}
	assertActivationEnvEmpty(t)
}

func TestGetSystemdSocketFD_ZeroFdsMessage(t *testing.T) {
	setSelfActivationEnv(t, "0", "")

	fd, err := GetSystemdSocketFD()
	assertUnsupportedActivation(t, fd, err)
	// Zero sockets must not be described as "more than one".
	if strings.Contains(err.Error(), "more than one") {
		t.Errorf("misleading multi-socket wording for LISTEN_FDS=0: %v", err)
	}
	if !strings.Contains(err.Error(), "LISTEN_FDS") || !strings.Contains(err.Error(), "0") {
		t.Errorf("error should mention LISTEN_FDS=0, got: %v", err)
	}
}

func TestGetSystemdSocketFD_MissingFds(t *testing.T) {
	// LISTEN_PID set without LISTEN_FDS is a broken activation handoff.
	setSelfActivationEnv(t, "", "")

	fd, err := GetSystemdSocketFD()
	assertUnsupportedActivation(t, fd, err)
	// Failed claim must leave activation env intact.
	if got := os.Getenv("LISTEN_PID"); got == "" {
		t.Error("LISTEN_PID cleared on missing LISTEN_FDS error")
	}
}

func TestGetSystemdSocketFD_MultipleFds(t *testing.T) {
	setSelfActivationEnv(t, "2", "")

	fd, err := GetSystemdSocketFD()
	assertUnsupportedActivation(t, fd, err)
	if got := os.Getenv("LISTEN_FDS"); got != "2" {
		t.Errorf("LISTEN_FDS cleared on multi-socket error, got %q", got)
	}
}

func TestGetSystemdSocketFD_KeepsEnvOnError(t *testing.T) {
	// Failed claim must not clear env (caller may inspect / retry policy).
	t.Setenv("LISTEN_PID", "1")
	t.Setenv("LISTEN_FDS", "1")

	_, err := GetSystemdSocketFD()
	if !errors.Is(err, ErrWrongPid) {
		t.Fatalf("err = %v, want ErrWrongPid", err)
	}
	if got := os.Getenv("LISTEN_PID"); got != "1" {
		t.Errorf("LISTEN_PID cleared on error, got %q", got)
	}
	if got := os.Getenv("LISTEN_FDS"); got != "1" {
		t.Errorf("LISTEN_FDS cleared on error, got %q", got)
	}
}

func TestParseSystemdListenFD_DoesNotClearEnv(t *testing.T) {
	// GetListener clears only after FileListener succeeds; parse must be side-effect free.
	setSelfActivationEnv(t, "1", "app.socket")

	fd, err := parseSystemdListenFD()
	if err != nil {
		t.Fatalf("parseSystemdListenFD: %v", err)
	}
	if fd != 3 {
		t.Errorf("fd = %d, want 3", fd)
	}
	assertActivationEnvSet(t)
}

func TestListenSystemd_NonSocket(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		// listenSystemd owns and closes the passed FD, so r.Close may report EBADF.
		if err := r.Close(); err != nil && !errors.Is(err, syscall.EBADF) {
			t.Errorf("close pipe reader: %v", err)
		}
	}()
	defer func() {
		if err := w.Close(); err != nil {
			t.Errorf("close pipe writer: %v", err)
		}
	}()

	_, err = listenSystemd(int(r.Fd()))
	if err == nil {
		t.Fatal("listenSystemd: expected error for pipe FD")
	}
	if !strings.Contains(err.Error(), "FileListener") {
		t.Errorf("error should mention FileListener, got: %v", err)
	}
}

func TestListenSystemd_FromTCP(t *testing.T) {
	base, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f, err := base.(*net.TCPListener).File()
	if err != nil {
		if closeErr := base.Close(); closeErr != nil {
			t.Errorf("close base listener: %v", closeErr)
		}
		t.Fatal(err)
	}
	// Close the original listener so only the duplicated FD remains.
	if err := base.Close(); err != nil {
		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("close duplicated listener file: %v", closeErr)
		}
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(f.Fd()))
	if closeErr := f.Close(); closeErr != nil {
		t.Errorf("close duplicated listener file: %v", closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("LISTEN_FDNAMES", "test.socket")
	ln, err := listenSystemd(fd)
	if err != nil {
		t.Fatalf("listenSystemd: %v", err)
	}
	defer func() {
		if err := ln.Close(); err != nil {
			t.Errorf("close listener: %v", err)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port == 0 {
		t.Errorf("unexpected addr %v", ln.Addr())
	}
}
