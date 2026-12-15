// Copyright 2026 Tamás Gulácsi.
//
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestHTMLEntryInputs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	root := write(".html", `<html><body>root</body></html>`)
	parent := write("01.02.html", `<html><body>parent</body></html>`)
	child := write("01.02.01.html", `<html><body>child</body></html>`)
	other := write("01.html", `<html><body>other</body></html>`)
	img := write("pic.png", "PNG")
	write("index.html", `<html><body><ul>`+
		`<li><a href="./01.html">1</a></li>`+
		`<li><a href="./01.02.html">1.2</a></li>`+
		`<li><a href="./01.02.01.html">1.2.1</a></li>`+
		`</ul></body></html>`)

	got, err := htmldocInputs([]string{img, child, other, parent, root})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root, other, parent, child}
	if !slices.Equal(got, want) {
		t.Errorf("htmldocInputs files = %v, want %v", got, want)
	}

	got, err = htmldocInputs([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("htmldocInputs dir = %v, want %v", got, want)
	}
}
