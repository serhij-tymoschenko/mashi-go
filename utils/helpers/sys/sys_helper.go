package sys

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func ExecuteCmd(ctx context.Context, command ...string) error {
	if len(command) == 0 {
		return fmt.Errorf("failed to run system command: empty command")
	}

	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return fmt.Errorf("command failed with exit code %d: %s: %w", exitErr.ExitCode(), strings.Join(command, " "), err)
		}
		return fmt.Errorf("failed to run system command %q: %w", strings.Join(command, " "), err)
	}

	return nil
}
