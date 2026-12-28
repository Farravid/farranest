//go:build !linux

package agent

import (
	"context"
	"errors"
	"io"
)

func systemCommand(context.Context, string, string, io.Writer) (int, error) {
	return -1, errors.New("approved commands only run on Linux")
}
