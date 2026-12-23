// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package cmd

import "testing"

// The process that opens the .rdp file must run with the quoted command line,
// not one Go builds from its arguments.
func TestWindowsStartFileCmdSetsCmdLine(t *testing.T) {
	path := `C:\Users\A&B\AppData\Local\Temp\RDP_zone_seat_user.rdp`
	cmd := windowsStartFileCmd(path)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil, want CmdLine set")
	}
	want := windowsStartFileCmdLine(windowsCmdExePath(), path)
	if cmd.SysProcAttr.CmdLine != want {
		t.Errorf("CmdLine = %q, want %q", cmd.SysProcAttr.CmdLine, want)
	}
}
