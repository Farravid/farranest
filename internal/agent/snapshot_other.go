//go:build !linux

package agent

import "errors"

// rootRunner: the copies run as a one-off systemd unit, Linux only.
func rootRunner() ResticRunner { return nil }

func freeBytes(string) (int64, error) { return 0, errors.New("solo en Linux") }
