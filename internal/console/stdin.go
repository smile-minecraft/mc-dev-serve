package console

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"
)

const (
	// DefaultPollInterval is how often the console log is re-read while the
	// stdin backend waits for output.
	DefaultPollInterval = 25 * time.Millisecond
	// DefaultQuietPeriod is how long the console log must stay quiet before
	// the captured output counts as complete.
	DefaultQuietPeriod = 200 * time.Millisecond
	// DefaultFirstOutputWindow bounds how long the stdin backend waits for the
	// first line the command produces. Servers answer a console command within
	// a few milliseconds, so a longer wait only delays the caller.
	DefaultFirstOutputWindow = time.Second
)

// StdinOptions wires the stdin backend to one running instance.
type StdinOptions struct {
	// Write delivers one console line to the server stdin; required.
	Write func(ctx context.Context, line string) error
	// LogPath returns the console log that receives the command output. A nil
	// function disables output capture, so the result carries no output.
	LogPath func() (string, error)
	// DefaultTimeout bounds a command whose request carries no timeout.
	DefaultTimeout time.Duration
	// PollInterval is how often the log is polled for new lines.
	PollInterval time.Duration
	// QuietPeriod is how long the log must stay quiet before the captured
	// output is returned.
	QuietPeriod time.Duration
	// FirstOutputWindow bounds the wait for the first captured line.
	FirstOutputWindow time.Duration
}

// StdinExecutor delivers commands through the stdin of a server process and
// captures the response from the console log the process writes to.
type StdinExecutor struct {
	opts StdinOptions
}

// NewStdinExecutor builds the stdin backend.
func NewStdinExecutor(opts StdinOptions) (*StdinExecutor, error) {
	if opts.Write == nil {
		return nil, errors.New("console: stdin write function is required")
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}
	if opts.QuietPeriod <= 0 {
		opts.QuietPeriod = DefaultQuietPeriod
	}
	if opts.FirstOutputWindow <= 0 {
		opts.FirstOutputWindow = DefaultFirstOutputWindow
	}
	return &StdinExecutor{opts: opts}, nil
}

// Exec writes the command to stdin and, when a console log is configured,
// collects the lines the server appends within the timeout.
func (e *StdinExecutor) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	cmd := NormalizeCommand(req.Command)
	res := ExecResult{Transport: string(TransportStdin), Command: cmd}
	if cmd == "" {
		return res, ErrEmptyCommand
	}

	timeout := NormalizeTimeout(req.Timeout)
	if req.Timeout <= 0 && e.opts.DefaultTimeout > 0 {
		timeout = NormalizeTimeout(e.opts.DefaultTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	path, offset := "", int64(0)
	if e.opts.LogPath != nil {
		if p, err := e.opts.LogPath(); err == nil && p != "" {
			path, offset = p, fileSize(p)
		}
	}
	if err := e.opts.Write(ctx, cmd); err != nil {
		res.DurationMs = millis(time.Since(start))
		return res, err
	}
	if path != "" {
		res.Output = e.capture(ctx, path, offset, start)
	}
	res.DurationMs = millis(time.Since(start))
	return res, nil
}

// capture reads the console log until the output goes quiet, the first output
// window closes without a line, or the context expires.
func (e *StdinExecutor) capture(ctx context.Context, path string, offset int64, start time.Time) string {
	var out strings.Builder
	last := start
	for {
		data, next, err := readNew(path, offset)
		if err == nil && len(data) > 0 {
			out.WriteString(data)
			offset = next
			last = time.Now()
		} else if out.Len() > 0 {
			if time.Since(last) >= e.opts.QuietPeriod {
				break
			}
		} else if time.Since(start) >= e.opts.FirstOutputWindow {
			break
		}
		select {
		case <-ctx.Done():
			return strings.TrimRight(out.String(), "\n")
		case <-time.After(e.opts.PollInterval):
		}
	}
	return strings.TrimRight(out.String(), "\n")
}

// fileSize reports the current size of path, or zero when it is missing.
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// readNew returns the bytes appended to path after offset. A log that shrank
// was truncated or rotated, so reading restarts at its beginning.
func readNew(path string, offset int64) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", offset, err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return "", offset, err
	}
	if info.Size() < offset {
		offset = 0
	}
	if info.Size() == offset {
		return "", offset, nil
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", offset, err
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return "", offset, err
	}
	return string(data), offset + int64(len(data)), nil
}
