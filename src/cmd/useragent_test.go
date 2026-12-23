// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cmd

import (
	"context"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserAgentNamesTheCLIAndItsVersion(t *testing.T) {
	if got, want := userAgent(), "gdn-cli/"+version; got != want {
		t.Fatalf("userAgent() = %q, want %q", got, want)
	}
}

func TestJSONRequestsSendTheUserAgent(t *testing.T) {
	t.Parallel()
	gotUA := make(chan string, 1)
	srv := newTLSTestServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA <- r.Header.Get("User-Agent")
		writeJSON(w, `{}`)
	}))
	defer srv.Close()

	if err := httpJSON(context.Background(), secureClient, "tok", http.MethodGet, srv.URL, nil, nil); err != nil {
		t.Fatalf("httpJSON: %v", err)
	}
	if got, want := <-gotUA, "gdn-cli/"+version; got != want {
		t.Fatalf("User-Agent = %q, want %q", got, want)
	}
}

// Every request the CLI sends must carry its User-Agent, so no non-test file
// but useragent.go may build or send a request with net/http directly: not its
// request constructors or package-level shortcuts, nor an *http.Client's
// Get, Head, Post or PostForm. Calls are resolved by type, so an import alias
// or a client variable of any name is caught.
func TestRequestsAreBuiltOnlyByNewRequest(t *testing.T) {
	forbiddenFuncs := map[string]bool{
		"NewRequest": true, "NewRequestWithContext": true,
		"Get": true, "Post": true, "Head": true, "PostForm": true,
	}
	forbiddenClientMethods := map[string]bool{
		"Get": true, "Post": true, "Head": true, "PostForm": true,
	}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if ok, err := build.Default.MatchFile(".", name); err != nil {
			t.Fatal(err)
		} else if !ok {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	// The source importer resolves imports with go list, which reads GOFLAGS
	// rather than this test's own flags; -mod=mod keeps it off a stale vendor
	// directory, as the Makefile's go test does.
	t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -mod=mod"))
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err := conf.Check("cmd", fset, files, info); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if filepath.Base(fset.Position(f.Pos()).Filename) == "useragent.go" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			fn, ok := info.Uses[sel.Sel].(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "net/http" {
				return true
			}
			recv := fn.Type().(*types.Signature).Recv()
			switch {
			case recv == nil && forbiddenFuncs[fn.Name()]:
				t.Errorf("%s: http.%s; build requests with newRequest", fset.Position(sel.Pos()), fn.Name())
			case recv != nil && isHTTPClient(recv.Type()) && forbiddenClientMethods[fn.Name()]:
				t.Errorf("%s: (*http.Client).%s; build requests with newRequest", fset.Position(sel.Pos()), fn.Name())
			}
			return true
		})
	}
}

// isHTTPClient reports whether t is net/http's Client or a pointer to it.
func isHTTPClient(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Client"
}
