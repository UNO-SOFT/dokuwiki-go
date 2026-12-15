// Copyright 2026 Tamás Gulácsi.
//
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

// htmldocInputs expands directory arguments into their HTML pages, drops
// non-HTML files, and orders pages the same way the dump writer does (root
// page first, then the order of index.html, then any remaining files).
func htmldocInputs(args []string) ([]string, error) {
	seen := make(map[string]struct{})
	var files []string
	add := func(p string) {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		files = append(files, p)
	}
	for _, arg := range args {
		fi, err := os.Stat(arg)
		if err != nil {
			return nil, fmt.Errorf("htmldoc input %s: %w", arg, err)
		}
		if fi.IsDir() {
			expanded, err := expandHTMLEntries(arg)
			if err != nil {
				return nil, err
			}
			for _, p := range expanded {
				add(p)
			}
			continue
		}
		if isHTMLFile(arg) {
			add(arg)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("htmldoc: no HTML input files")
	}
	if len(files) > 1 {
		dir := filepath.Dir(files[0])
		sameDir := true
		for _, f := range files[1:] {
			if filepath.Dir(f) != dir {
				sameDir = false
				break
			}
		}
		if sameDir {
			ordered, err := orderHTMLFiles(dir, files)
			if err != nil {
				return nil, err
			}
			if ordered != nil {
				files = ordered
			}
		}
	}
	return files, nil
}

func expandHTMLEntries(dir string) ([]string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	var files []string
	add := func(p string) {
		p = filepath.Clean(p)
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		files = append(files, p)
	}
	root := filepath.Join(absDir, ".html")
	if isHTMLFile(root) {
		if _, err := os.Stat(root); err == nil {
			add(root)
		}
	}
	order, err := indexHTMLOrder(absDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	indexName := filepath.Join(absDir, "index.html")
	for _, p := range order {
		if p != indexName {
			add(p)
		}
	}
	err = filepath.WalkDir(absDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !isHTMLFile(p) || p == indexName {
			return nil
		}
		add(p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func orderHTMLFiles(dir string, files []string) ([]string, error) {
	index, err := indexHTMLOrder(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	byPath := make(map[string]struct{}, len(files))
	for _, f := range files {
		byPath[f] = struct{}{}
	}
	var ordered []string
	seen := make(map[string]struct{}, len(files))
	if root := filepath.Join(filepath.Clean(dir), ".html"); isHTMLFile(root) {
		if _, ok := byPath[root]; ok {
			ordered = append(ordered, root)
			seen[root] = struct{}{}
		}
	}
	for _, p := range index {
		if _, ok := byPath[p]; !ok {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		ordered = append(ordered, p)
	}
	for _, f := range files {
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		ordered = append(ordered, f)
	}
	return ordered, nil
}

func indexHTMLOrder(dir string) ([]string, error) {
	fh, err := os.Open(filepath.Join(dir, "index.html"))
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	doc, err := goquery.NewDocumentFromReader(fh)
	if err != nil {
		return nil, err
	}
	var files []string
	seen := make(map[string]struct{})
	doc.Find("a[href]").Each(func(_ int, sel *goquery.Selection) {
		href, _ := sel.Attr("href")
		if i := strings.IndexAny(href, "?#"); i >= 0 {
			href = href[:i]
		}
		if href == "" || strings.Contains(href, "://") ||
			strings.HasPrefix(href, "/") || strings.HasPrefix(href, "#") {
			return
		}
		rel := filepath.FromSlash(strings.TrimPrefix(href, "./"))
		p := filepath.Clean(filepath.Join(dir, rel))
		if !isHTMLFile(p) {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		if _, err := os.Stat(p); err != nil {
			return
		}
		seen[p] = struct{}{}
		files = append(files, p)
	})
	return files, nil
}

func isHTMLFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".html", ".htm":
		return true
	}
	return false
}

func runHtmldoc(ctx context.Context, dest, charset string, browserWidth int, files []string) error {
	if dest == "" {
		dest = "-"
	}
	htmldoc, dataDir, err := mkHtmldocDataDir(ctx)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dataDir)
	args := append(append(make([]string, 0, 10+len(files)),
		"--datadir", dataDir,
		"--charset", charset,
		"--browserwidth", strconv.Itoa(browserWidth),
		"-t", "pdf14",
		"-f", dest,
	), files...)
	cmd := exec.CommandContext(ctx, htmldoc, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
