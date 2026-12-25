package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var out bytes.Buffer
	code := run([]string{"version"}, &out)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}
	if !strings.Contains(out.String(), "mc-dev-serve") {
		t.Fatalf("expected version output to contain binary name, got %q", out.String())
	}
}

func TestRunDefaultHelp(t *testing.T) {
	var out bytes.Buffer
	code := run(nil, &out)
	if code != 0 {
		t.Fatalf("expected exit code 0, got %d", code)
	}
	if !strings.Contains(out.String(), "Planned commands:") {
		t.Fatalf("expected default help text, got %q", out.String())
	}
}
