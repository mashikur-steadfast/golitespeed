//go:build !linux

package lsapi

import "os/exec"

func setProcCreds(_ *exec.Cmd, _, _ uint32) {}
