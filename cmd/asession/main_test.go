package main

import (
	"os/exec"
	"testing"
)

func TestExitCode(t *testing.T) {
	t.Parallel()
	for script, want := range map[string]int{
		"exit 0":        0,
		"exit 3":        3,
		"kill -TERM $$": 143,
		"kill -INT $$":  130,
	} {
		cmd := exec.Command("sh", "-c", script)
		_ = cmd.Run()
		if got := exitCode(cmd.ProcessState); got != want {
			t.Errorf("%s: exit code %d, want %d", script, got, want)
		}
	}
	if got := exitCode(nil); got != 1 {
		t.Errorf("no process state: %d, want 1", got)
	}
}
