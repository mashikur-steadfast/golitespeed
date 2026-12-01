//go:build linux

package security

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

const cgroupRoot = "/sys/fs/cgroup/golitespeed"

// ApplyTenantCgroup configures cgroups v2 CPU, memory, and PIDs limits for a tenant.
func ApplyTenantCgroup(tenant string, memoryMB int, cpuPercent int, pidsMax int) error {
	if memoryMB <= 0 && cpuPercent <= 0 && pidsMax <= 0 {
		return nil
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		return fmt.Errorf("cgroups v2 not available: %w", err)
	}

	dir := filepath.Join(cgroupRoot, filepath.Base(tenant))
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	if memoryMB > 0 {
		bytesVal := strconv.FormatInt(int64(memoryMB)*1024*1024, 10)
		if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte(bytesVal), 0644); err != nil {
			return err
		}
	}
	if cpuPercent > 0 {
		// 100ms period (100000 us); e.g. 50% => "50000 100000"
		quota := cpuPercent * 1000
		val := fmt.Sprintf("%d 100000", quota)
		if err := os.WriteFile(filepath.Join(dir, "cpu.max"), []byte(val), 0644); err != nil {
			return err
		}
	}
	if pidsMax > 0 {
		if err := os.WriteFile(filepath.Join(dir, "pids.max"), []byte(strconv.Itoa(pidsMax)), 0644); err != nil {
			return err
		}
	}
	return nil
}
