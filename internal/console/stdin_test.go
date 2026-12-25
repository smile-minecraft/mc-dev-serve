package console

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStdinExecutorCapturesConsoleOutput(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "console.log")
	if err := os.WriteFile(logPath, []byte("[12:00:00] boot\n"), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}

	var written []string
	exec, err := NewStdinExecutor(StdinOptions{
		Write: func(_ context.Context, line string) error {
			written = append(written, line)
			file, openErr := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
			if openErr != nil {
				return openErr
			}
			defer func() { _ = file.Close() }()
			_, writeErr := file.WriteString("[12:00:01] " + line + " -> ok\n")
			return writeErr
		},
		LogPath:           func() (string, error) { return logPath, nil },
		PollInterval:      2 * time.Millisecond,
		QuietPeriod:       10 * time.Millisecond,
		FirstOutputWindow: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewStdinExecutor: %v", err)
	}

	res, err := exec.Exec(context.Background(), ExecRequest{Command: "/tick freeze", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if len(written) != 1 || written[0] != "tick freeze" {
		t.Fatalf("stdin received %q, want the command without its slash", written)
	}
	if res.Transport != string(TransportStdin) || res.Command != "tick freeze" {
		t.Fatalf("result = %+v", res)
	}
	if res.Output != "[12:00:01] tick freeze -> ok" {
		t.Fatalf("output = %q", res.Output)
	}
	if res.DurationMs <= 0 {
		t.Fatalf("durationMs = %v", res.DurationMs)
	}
}

func TestStdinExecutorWithoutLogReturnsNoOutput(t *testing.T) {
	var written []string
	exec, err := NewStdinExecutor(StdinOptions{
		Write: func(_ context.Context, line string) error {
			written = append(written, line)
			return nil
		},
		FirstOutputWindow: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewStdinExecutor: %v", err)
	}
	start := time.Now()
	res, err := exec.Exec(context.Background(), ExecRequest{Command: "op Steve", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("exec without a log waited %v", time.Since(start))
	}
	if res.Output != "" {
		t.Fatalf("output = %q, want empty", res.Output)
	}
	if len(written) != 1 || written[0] != "op Steve" {
		t.Fatalf("stdin received %q", written)
	}
}

func TestStdinExecutorStopsWaitingWhenNothingAppears(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "console.log")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	exec, err := NewStdinExecutor(StdinOptions{
		Write:             func(context.Context, string) error { return nil },
		LogPath:           func() (string, error) { return logPath, nil },
		PollInterval:      2 * time.Millisecond,
		FirstOutputWindow: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewStdinExecutor: %v", err)
	}
	start := time.Now()
	res, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("exec waited %v for output that never came", elapsed)
	}
	if res.Output != "" {
		t.Fatalf("output = %q, want empty", res.Output)
	}
}

func TestStdinExecutorHonoursTimeout(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "console.log")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	exec, err := NewStdinExecutor(StdinOptions{
		Write:             func(context.Context, string) error { return nil },
		LogPath:           func() (string, error) { return logPath, nil },
		PollInterval:      2 * time.Millisecond,
		FirstOutputWindow: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewStdinExecutor: %v", err)
	}
	start := time.Now()
	res, err := exec.Exec(context.Background(), ExecRequest{Command: "list", Timeout: 60 * time.Millisecond})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("exec outlived its timeout: %v", elapsed)
	}
	if res.Output != "" {
		t.Fatalf("output = %q, want empty", res.Output)
	}
}

func TestStdinExecutorPropagatesWriteErrors(t *testing.T) {
	boom := errors.New("stdin is closed")
	exec, err := NewStdinExecutor(StdinOptions{
		Write: func(context.Context, string) error { return boom },
	})
	if err != nil {
		t.Fatalf("NewStdinExecutor: %v", err)
	}
	if _, err := exec.Exec(context.Background(), ExecRequest{Command: "list"}); !errors.Is(err, boom) {
		t.Fatalf("Exec error = %v, want the write error", err)
	}
}

func TestStdinExecutorRejectsEmptyCommand(t *testing.T) {
	exec, err := NewStdinExecutor(StdinOptions{Write: func(context.Context, string) error { return nil }})
	if err != nil {
		t.Fatalf("NewStdinExecutor: %v", err)
	}
	if _, err := exec.Exec(context.Background(), ExecRequest{Command: "  "}); !errors.Is(err, ErrEmptyCommand) {
		t.Fatalf("Exec error = %v, want ErrEmptyCommand", err)
	}
	if _, err := NewStdinExecutor(StdinOptions{}); err == nil {
		t.Fatal("NewStdinExecutor accepted an executor without a write function")
	}
}
