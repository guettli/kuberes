package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestParseHistory(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]time.Duration{"14d": 14 * 24 * time.Hour, "1.5d": 36 * time.Hour, "36h": 36 * time.Hour} {
		got, err := parseHistory(in)
		if err != nil || got != want {
			t.Errorf("parseHistory(%q) = %v, %v; want %v", in, got, err, want)
		}
	}

	for _, in := range []string{"", "d", "-1d", "0h", "two weeks"} {
		_, err := parseHistory(in)
		if err == nil {
			t.Errorf("parseHistory(%q): no error", in)
		}
	}
}

func TestInvalidFlags(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"-o", "yaml"},
		{"--history", "x"},
		{"--cpu-percentile", "0"},
		{"--memory-buffer", "-1"},
	} {
		var out bytes.Buffer

		cmd := newRootCmd(&out)
		cmd.SetArgs(args)
		cmd.SetErr(&out)

		err := cmd.ExecuteContext(t.Context())
		if err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("%v: error %v", args, err)
		}
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	cmd := newRootCmd(&out)
	cmd.SetArgs([]string{"version"})

	err := cmd.ExecuteContext(t.Context())
	if err != nil || out.Len() == 0 {
		t.Errorf("version: %q %v", out.String(), err)
	}
}
