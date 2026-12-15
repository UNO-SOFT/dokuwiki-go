// Copyright 2026 Tamás Gulácsi.
//
// SPDX-License-Identifier: AGPL-3.0

package dump

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/google/renameio/v2"
)

type converter struct {
	root      string
	dstDir    string
	flatSrc   bool
	seenMedia map[string]struct{}
}

type convertedPage struct {
	id       string
	rel      string
	flatHRef string
	flatRel  string
}

// Convert converts a dump directory (hierarchical or already flat) into a
// flat dump with separate image files, suitable as input for htmldoc.
func Convert(ctx context.Context, srcDir, dstDir, root string) error {
	if srcDir == "" {
		return fmt.Errorf("convert: missing source directory")
	}
	if dstDir == "" {
		return fmt.Errorf("convert: missing destination directory")
	}
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return fmt.Errorf("convert: create %s: %w", dstDir, err)
	}

	c := &converter{
		root:      root,
		dstDir:    dstDir,
		seenMedia: make(map[string]struct{}),
	}

	var pages []convertedPage
	byRel := make(map[string]convertedPage)
	var nested bool
	err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "index.html" || !strings.HasSuffix(rel, ".html") {
			return nil
		}
		if strings.Contains(rel, "/") {
			nested = true
		}
		id, err := relToID(rel)
		if err != nil {
			return err
		}
		pg := convertedPage{id: id, rel: rel}
		pages = append(pages, pg)
		byRel[rel] = pg
		return nil
	})
	if err != nil {
		return fmt.Errorf("convert: walk %s: %w", srcDir, err)
	}
	if len(pages) == 0 {
		return fmt.Errorf("convert: no HTML pages found under %s", srcDir)
	}
	_, err = os.Stat(filepath.Join(srcDir, ".html"))
	flatSrc := !nested && err == nil
	c.flatSrc = flatSrc
	if flatSrc {
		root = ""
		for i, pg := range pages {
			pg.flatHRef = "./" + pg.rel
			pg.flatRel = pg.rel
			pages[i] = pg
		}
	} else {
		if root == "" {
			ids := make([]string, 0, len(pages))
			for _, pg := range pages {
				ids = append(ids, pg.id)
			}
			root = commonRoot(ids)
			c.root = root
		}
		for i, pg := range pages {
			pg.flatHRef = flatHRef(pg.id, root)
			pg.flatRel = strings.TrimPrefix(pg.flatHRef, "./")
			pages[i] = pg
		}
	}

	titles, err := readIndexTitles(filepath.Join(srcDir, "index.html"), byRel)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("convert: read index: %w", err)
	}

	for _, pg := range pages {
		srcPath := filepath.Join(srcDir, filepath.FromSlash(pg.rel))
		dstPath := filepath.Join(dstDir, filepath.FromSlash(pg.flatRel))
		if err := c.convertPage(srcPath, dstPath); err != nil {
			return fmt.Errorf("convert %s: %w", pg.rel, err)
		}
	}

	elts := make([]Element, 0, len(pages))
	v := &visitor{flat: true, root: root}
	for _, pg := range pages {
		title := titles[pg.id]
		if title == "" {
			title = pg.id
		}
		el := Element{
			ID:      pg.id,
			Title:   title,
			visitor: v,
		}
		if flatSrc {
			el.href = "./" + pg.flatRel
		}
		elts = append(elts, el)
	}
	fh, err := renameio.NewPendingFile(filepath.Join(dstDir, "index.html"), renameio.WithPermissions(0644))
	if err != nil {
		return fmt.Errorf("convert: create index: %w", err)
	}
	defer fh.Cleanup()
	if err := WriteIndex(fh, nil, elts); err != nil {
		return fmt.Errorf("convert: write index: %w", err)
	}
	if err := fh.CloseAtomicallyReplace(); err != nil {
		return fmt.Errorf("convert: write index: %w", err)
	}
	return nil
}

func (c *converter) convertPage(srcPath, dstPath string) error {
	b, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}

	var errs []error
	if !c.flatSrc {
		doc.Find("a[data-wiki-id]").Each(func(_ int, sel *goquery.Selection) {
			id, ok := sel.Attr("data-wiki-id")
			if !ok {
				return
			}
			sel.SetAttr("href", flatHRef(id, c.root))
		})
	}

	doc.Find("img.media").Each(func(_ int, sel *goquery.Selection) {
		src, ok := sel.Attr("src")
		if !ok || src == "" {
			return
		}
		if strings.HasPrefix(src, "data:") {
			name, err := c.storeDataURL(src)
			if err != nil {
				errs = append(errs, fmt.Errorf("image data URL: %w", err))
				return
			}
			sel.SetAttr("src", "./"+name)
			return
		}
		if !isLocalImageRef(src) {
			return
		}
		name := path.Base(strings.SplitN(src, "?", 2)[0])
		if name == "." || name == ".." || name == "" {
			return
		}
		srcFile := filepath.Join(filepath.Dir(srcPath), filepath.FromSlash(strings.TrimPrefix(src, "./")))
		if err := c.copyMedia(name, srcFile); err != nil {
			if os.IsNotExist(err) {
				return
			}
			errs = append(errs, fmt.Errorf("image %s: %w", src, err))
			return
		}
		sel.SetAttr("src", "./"+name)
	})

	html, err := doc.Html()
	if err != nil {
		return fmt.Errorf("render: %w", err)
	}
	html = ensureHTMLHead(html)
	if err := os.MkdirAll(filepath.Dir(dstPath), 0775); err != nil {
		return err
	}
	return renameio.WriteFile(dstPath, []byte(html), 0644)
}

func (c *converter) storeDataURL(src string) (string, error) {
	head, data, ok := strings.Cut(strings.TrimPrefix(src, "data:"), ",")
	if !ok {
		return "", fmt.Errorf("invalid data URL")
	}
	parts := strings.Split(head, ";")
	isBase64 := false
	for _, p := range parts[1:] {
		if strings.EqualFold(p, "base64") {
			isBase64 = true
		}
	}
	mediaType := parts[0]
	var content []byte
	var err error
	if isBase64 {
		content, err = base64.StdEncoding.DecodeString(data)
		if err != nil {
			content, err = base64.RawStdEncoding.DecodeString(data)
		}
	} else {
		var s string
		s, err = url.PathUnescape(data)
		content = []byte(s)
	}
	if err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}
	ct, _, parseErr := mime.ParseMediaType(mediaType)
	if parseErr != nil {
		ct = mediaType
	}
	_, ext, _ := strings.Cut(ct, "/")
	if ext == "" {
		ext = "bin"
	}
	sum := sha256.Sum256(content)
	name := base64.URLEncoding.EncodeToString(sum[:]) + "." + ext
	if _, ok := c.seenMedia[name]; ok {
		return name, nil
	}
	if err := c.writeMedia(name, bytes.NewReader(content)); err != nil {
		return "", err
	}
	return name, nil
}

func (c *converter) copyMedia(name, srcFile string) error {
	if _, ok := c.seenMedia[name]; ok {
		return nil
	}
	fh, err := os.Open(srcFile)
	if err != nil {
		return err
	}
	defer fh.Close()
	return c.writeMedia(name, fh)
}

func (c *converter) writeMedia(name string, r io.Reader) error {
	dst := filepath.Join(c.dstDir, filepath.Base(name))
	fh, err := renameio.NewPendingFile(dst, renameio.WithPermissions(0644))
	if err != nil {
		return err
	}
	defer fh.Cleanup()
	if _, err := io.Copy(fh, r); err != nil {
		return err
	}
	if err := fh.CloseAtomicallyReplace(); err != nil {
		return err
	}
	c.seenMedia[name] = struct{}{}
	return nil
}

func readIndexTitles(indexPath string, byRel map[string]convertedPage) (map[string]string, error) {
	titles := make(map[string]string)
	fh, err := os.Open(indexPath)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	doc, err := goquery.NewDocumentFromReader(fh)
	if err != nil {
		return nil, err
	}
	doc.Find("a[href]").Each(func(_ int, sel *goquery.Selection) {
		href, _ := sel.Attr("href")
		href = strings.TrimPrefix(href, "./")
		if i := strings.IndexAny(href, "?#"); i >= 0 {
			href = href[:i]
		}
		if strings.Contains(href, ":") || strings.HasPrefix(href, "/") {
			return
		}
		pg, ok := byRel[href]
		if !ok {
			if pg, ok = byRel[path.Clean(href)]; !ok {
				return
			}
		}
		if title := strings.TrimSpace(sel.Text()); title != "" {
			titles[pg.id] = title
		}
	})
	return titles, nil
}

func relToID(rel string) (string, error) {
	base := strings.TrimSuffix(rel, ".html")
	parts := strings.Split(base, "/")
	for i, part := range parts {
		u, err := url.QueryUnescape(part)
		if err != nil {
			return "", fmt.Errorf("unescape %q: %w", part, err)
		}
		parts[i] = u
	}
	return strings.Join(parts, ":"), nil
}

// commonRoot returns the longest common prefix of the given page IDs,
// compared on ':'-separated namespace components.
func commonRoot(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	first := strings.Split(ids[0], ":")
	n := len(first)
	for _, id := range ids[1:] {
		parts := strings.Split(id, ":")
		m := min(n, len(parts))
		for n = 0; n < m; n++ {
			if first[n] != parts[n] {
				break
			}
		}
		if n == 0 {
			return ""
		}
	}
	return strings.Join(first[:n], ":")
}

func flatHRef(id, root string) string {
	return "./" + id2ref(mkod(strings.TrimPrefix(id, root)))
}

func isLocalImageRef(src string) bool {
	if strings.HasPrefix(src, "//") || strings.HasPrefix(src, "/") || strings.HasPrefix(src, "#") {
		return false
	}
	return !strings.Contains(src, "://")
}

const goqueryMetaCT = `<meta http-equiv="Content-Type" content="text/html; charset=UTF-8"/>`

func stripHeadMeta(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '<' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i + 1
		for j < len(s) && strings.ContainsRune(" \t\r\n", rune(s[j])) {
			j++
		}
		if j+4 <= len(s) && strings.EqualFold(s[j:j+4], "meta") {
			k := j + 4
			if k >= len(s) || strings.ContainsRune(" \t\r\n/>", rune(s[k])) {
				if end := strings.IndexByte(s[i:], '>'); end >= 0 {
					i += end + 1
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func ensureHTMLHead(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	lower := strings.ToLower(s)
	if !strings.HasPrefix(lower, "<!doctype") {
		s = "<!DOCTYPE html>\n" + s
		lower = strings.ToLower(s)
	}
	// goquery wraps documents in <html>; dump's own output omits the opening tag.
	if i := strings.Index(lower, "<!doctype"); i >= 0 {
		if j := strings.IndexByte(s[i:], '>'); j >= 0 {
			at := i + j + 1
			rest := strings.TrimLeft(s[at:], " \t\r\n")
			if strings.HasPrefix(strings.ToLower(rest), "<html>") {
				s = s[:at] + "\n" + rest[len("<html>"):]
			}
		}
	}
	lower = strings.ToLower(s)
	if headStart := strings.Index(lower, "<head"); headStart >= 0 {
		if gt := strings.IndexByte(s[headStart:], '>'); gt >= 0 {
			openEnd := headStart + gt + 1
			if closeRel := strings.Index(lower[openEnd:], "</head>"); closeRel >= 0 {
				inner := s[openEnd : openEnd+closeRel]
				if strings.TrimSpace(stripHeadMeta(inner)) == "" {
					return s[:openEnd] + metaCT + s[openEnd+closeRel:]
				}
			}
		}
	}
	s = strings.Replace(s, goqueryMetaCT, strings.TrimSuffix(metaCT, "\n"), 1)
	lower = strings.ToLower(s)
	if strings.Contains(lower, `http-equiv="content-type"`) || strings.Contains(lower, "<meta charset") {
		return s
	}
	idx := strings.Index(lower, "<head")
	if idx >= 0 {
		if end := strings.IndexByte(s[idx:], '>'); end >= 0 {
			at := idx + end + 1
			return s[:at] + "\n" + metaCT + s[at:]
		}
	}
	return s
}
