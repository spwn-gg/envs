//go:build !darwin && !linux

package osproc

import (
	"errors"
	"fmt"
)

func infoOf(pid int) (procInfo, error) {
	return procInfo{}, fmt.Errorf("inspecting pid %d: %w", pid, errors.ErrUnsupported)
}
