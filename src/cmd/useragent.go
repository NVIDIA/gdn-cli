// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"io"
	"net/http"
)

// userAgent names the CLI and its build version to the services it calls, as
// `gdn-cli/<version>`. GDN services read it to tell CLI traffic from other
// callers.
func userAgent() string {
	return "gdn-cli/" + version
}

// newRequest is http.NewRequestWithContext with the CLI's User-Agent set. Every
// request the CLI sends is built here.
func newRequest(ctx context.Context, method, url string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent())
	return req, nil
}
