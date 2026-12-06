package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

const signalHelperEnvironment = "FILE_INGESTION_SIGNAL_HELPER"

func TestSignalContextSubprocess(t *testing.T) {
	if mode := os.Getenv(signalHelperEnvironment); mode != "" {
		runSignalHelper(t, mode)
		return
	}

	t.Run("first signal cancels the context", func(t *testing.T) {
		helper := startSignalHelper(t, "cancel")
		lines := helper.outputLines()
		waitForOutput(t, helper, lines, "ready")

		if err := helper.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("Signal() error = %v", err)
		}
		waitForOutput(t, helper, lines, "cancelled")

		if err := helper.cmd.Wait(); err != nil {
			t.Fatalf("helper exited with error = %v, stderr = %s", err, helper.stderr.String())
		}
	})

	t.Run("second signal terminates the process", func(t *testing.T) {
		helper := startSignalHelper(t, "terminate")
		lines := helper.outputLines()
		waitForOutput(t, helper, lines, "ready")

		if err := helper.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("Signal() error = %v", err)
		}
		waitForOutput(t, helper, lines, "first-signal-received")

		if err := helper.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("Signal() error = %v", err)
		}

		err := helper.cmd.Wait()
		exitError, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("helper exit error = %v, want exit error, stderr = %s", err, helper.stderr.String())
		}
		status, ok := exitError.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
			t.Fatalf("helper exit status = %v, want termination by %v", exitError.ProcessState, syscall.SIGTERM)
		}
	})
}

func TestIsExpectedCancellation(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{name: "cancellation", err: context.Canceled, want: true},
		{name: "wrapped cancellation", err: fmt.Errorf("start application: %w", context.Canceled), want: true},
		{name: "deadline exceeded", err: context.DeadlineExceeded, want: false},
		{name: "other error", err: errors.New("boom"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsExpectedCancellation(tt.err); got != tt.want {
				t.Errorf("IsExpectedCancellation(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

type signalHelper struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr *bytes.Buffer
}

func startSignalHelper(t *testing.T, mode string) *signalHelper {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSignalContextSubprocess$")
	cmd.Env = append(os.Environ(), signalHelperEnvironment+"="+mode)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("cmd.StdoutPipe() error = %v", err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start() error = %v", err)
	}
	return &signalHelper{cmd: cmd, stdout: stdout, stderr: stderr}
}

func (h *signalHelper) outputLines() <-chan string {
	lines := make(chan string, 16)

	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(h.stdout)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		if err := scanner.Err(); err != nil {
			_ = err
		}
	}()
	return lines
}

func waitForOutput(t *testing.T, helper *signalHelper, lines <-chan string, want string) {
	t.Helper()

	deadline := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("helper output closed before %q, stderr = %s", want, helper.stderr.String())
			}
			if strings.Contains(line, want) {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for helper output %q, stderr = %s", want, helper.stderr.String())
		}
	}
}

func runSignalHelper(t *testing.T, mode string) {
	t.Helper()

	ctx, stop := SignalContext(context.Background(), syscall.SIGTERM)
	defer stop()

	fmt.Println("ready")
	<-ctx.Done()

	if mode == "cancel" {
		fmt.Println("cancelled")
		return
	}

	fmt.Println("first-signal-received")
	select {}
}
