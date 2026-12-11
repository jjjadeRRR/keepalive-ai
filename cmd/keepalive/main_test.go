package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestHelpAndInvalidInput(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"worker", "--help"}, {"worker", "connect", "--help"}} {
		var out, stderr bytes.Buffer
		if code := run(context.Background(), args, &out, &stderr); code != 0 {
			t.Fatalf("%v: code %d, %s", args, code, stderr.String())
		}
		if !strings.Contains(out.String(), "worker connect") {
			t.Fatalf("missing help: %s", out.String())
		}
	}
	for _, args := range [][]string{{}, {"unknown"}, {"worker", "connect"}, {"worker", "connect", "--provider", "antigravity", "--token", "do-not-print-me"}, {"worker", "connect", "--bad-token=do-not-print-me"}} {
		var out, stderr bytes.Buffer
		if code := run(context.Background(), args, &out, &stderr); code != 2 {
			t.Fatalf("%v: code %d", args, code)
		}
		if strings.Contains(stderr.String()+out.String(), "do-not-print-me") {
			t.Fatal("credential echoed in invalid-input error")
		}
	}
}
