//go:build linux

package osproc

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// clockTicks is USER_HZ, which is 100 on every Linux architecture Go supports.
const clockTicks = 100

var (
	bootOnce sync.Once
	bootTime time.Time
	bootErr  error
)

func btime() (time.Time, error) {
	bootOnce.Do(func() {
		f, err := os.Open("/proc/stat")
		if err != nil {
			bootErr = err
			return
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "btime "); ok {
				sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
				if err != nil {
					bootErr = err
					return
				}
				bootTime = time.Unix(sec, 0)
				return
			}
		}
		bootErr = fmt.Errorf("btime not found in /proc/stat")
	})
	return bootTime, bootErr
}

func infoOf(pid int) (procInfo, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return procInfo{}, err
	}
	// comm (field 2) may contain spaces and parentheses; fields resume after
	// the last ')'.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return procInfo{}, fmt.Errorf("parsing /proc/%d/stat", pid)
	}
	f := strings.Fields(s[i+1:])
	// f[0] is field 3 (state); field 22 (starttime) is f[19].
	if len(f) < 20 {
		return procInfo{}, fmt.Errorf("parsing /proc/%d/stat: %d fields", pid, len(f))
	}
	ticks, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return procInfo{}, fmt.Errorf("parsing /proc/%d/stat starttime: %w", pid, err)
	}
	bt, err := btime()
	if err != nil {
		return procInfo{}, err
	}
	start := bt.Add(time.Duration(ticks) * time.Second / clockTicks)
	return procInfo{start: start, zombie: f[0] == "Z" || f[0] == "X", stopped: f[0] == "T" || f[0] == "t"}, nil
}
