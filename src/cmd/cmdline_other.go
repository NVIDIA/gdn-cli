// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package cmd

import "os/exec"

// setWindowsCmdLine does nothing outside Windows.
func setWindowsCmdLine(*exec.Cmd, string) {
	// Outside Windows a process gets its arguments as a list, so there is no
	// command line to set.
}
