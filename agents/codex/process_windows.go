//go:build windows

package codex

import (
	"os/exec"
	"time"
)

const processCancellationScope = "direct_process_only"

func configureProcess(command *exec.Cmd) { command.WaitDelay = 5 * time.Second }
