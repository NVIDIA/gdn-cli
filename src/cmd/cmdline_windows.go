// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package cmd

import (
	"os/exec"
	"syscall"
)

// setWindowsCmdLine makes c run with line as its verbatim command line, in
// place of the one Go builds by escaping c.Args.
func setWindowsCmdLine(c *exec.Cmd, line string) {
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
}
