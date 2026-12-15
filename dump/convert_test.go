// Copyright 2026 Tamás Gulácsi.
//
// SPDX-License-Identifier: AGPL-3.0

package dump

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

func TestConvert(t *testing.T) {
	const root = "unosoft:alfa:kezikonyv:bruno3"
	srcDir, dstDir := t.TempDir(), t.TempDir()

	png := []byte("\x89PNG\r\n\x1a\nfake")
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	sum := sha256.Sum256(png)
	imageName := base64.URLEncoding.EncodeToString(sum[:]) + ".png"

	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(srcDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	writeFile("unosoft/alfa/kezikonyv/bruno3.html", `<html><head></head><body>`+
		`<a data-wiki-id="`+root+`:01_altalanos" href="./bruno3/01_altalanos.html">Child</a>`+
		`<img class="media" src="`+dataURL+`">`+
		`</body></html>`)
	writeFile("unosoft/alfa/kezikonyv/bruno3/01_altalanos.html", `<html><head></head><body>`+
		`<a data-wiki-id="`+root+`:01_altalanos:01_resz" href="./01_altalanos/01_resz.html">Grandchild</a>`+
		`<img class="media" src="./pic.png">`+
		`</body></html>`)
	writeFile("unosoft/alfa/kezikonyv/bruno3/pic.png", "PNGDATA")
	writeFile("unosoft/alfa/kezikonyv/bruno3/01_altalanos/01_resz.html", `<html><head></head><body>Leaf</body></html>`)
	writeFile("index.html", `<html><body><ul>`+
		`<li><a href="./unosoft/alfa/kezikonyv/bruno3.html">Root</a></li>`+
		`<li><a href="./unosoft/alfa/kezikonyv/bruno3/01_altalanos.html">Child Title</a></li>`+
		`<li><a href="./unosoft/alfa/kezikonyv/bruno3/01_altalanos/01_resz.html">Leaf Title</a></li>`+
		`</ul></body></html>`)

	if err := Convert(context.Background(), srcDir, dstDir, root); err != nil {
		t.Fatal(err)
	}

	readFile := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dstDir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	hrefs := func(name string) []string {
		t.Helper()
		f, err := os.Open(filepath.Join(dstDir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		doc, err := goquery.NewDocumentFromReader(f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		doc.Find("a[href]").Each(func(_ int, sel *goquery.Selection) {
			href, _ := sel.Attr("href")
			out = append(out, href)
		})
		return out
	}
	hasHref := func(name, want string) bool {
		for _, h := range hrefs(name) {
			if h == want {
				return true
			}
		}
		return false
	}

	for _, name := range []string{".html", "01.html", "01.01.html", "index.html", imageName, "pic.png"} {
		if _, err := os.Stat(filepath.Join(dstDir, name)); err != nil {
			t.Errorf("missing output %s: %v", name, err)
		}
	}
	if got := readFile(imageName); got != string(png) {
		t.Errorf("image content = %q, want %q", got, png)
	}
	if got := readFile("pic.png"); got != "PNGDATA" {
		t.Errorf("copied image content = %q", got)
	}
	rootHTML := readFile(".html")
	if !hasHref(".html", "./01.html") {
		t.Errorf("root page missing flat child link, got hrefs %v in %s", hrefs(".html"), rootHTML)
	}
	if !strings.Contains(rootHTML, `src="./`+imageName+`"`) {
		t.Errorf("root page missing extracted image ref %s", imageName)
	}
	if !hasHref("01.html", "./01.01.html") {
		t.Errorf("child page missing flat grandchild link, got %v", hrefs("01.html"))
	}
	if !strings.Contains(readFile("01.html"), `src="./pic.png"`) {
		t.Errorf("child page missing copied image ref")
	}
	indexHTML := readFile("index.html")
	for _, want := range []string{`href="./01.html"`, `href="./01.01.html"`, "Child Title", "Leaf Title"} {
		if !strings.Contains(indexHTML, want) {
			t.Errorf("index missing %q:\n%s", want, indexHTML)
		}
	}
	if strings.Contains(indexHTML, `href="./.html"`) {
		t.Errorf("index should not contain root entry:\n%s", indexHTML)
	}
}

func TestCommonRoot(t *testing.T) {
	for _, tc := range []struct {
		ids  []string
		want string
	}{
		{[]string{"a:b:c", "a:b:d"}, "a:b"},
		{[]string{"a:b", "a:c"}, "a"},
		{[]string{"a:foo", "a:foobar"}, "a"},
		{[]string{"a:b"}, "a:b"},
		{[]string{"a:b", "c:d"}, ""},
		{nil, ""},
	} {
		if got := commonRoot(tc.ids); got != tc.want {
			t.Errorf("commonRoot(%q) = %q, want %q", tc.ids, got, tc.want)
		}
	}
}

func TestConvertDeducedRoot(t *testing.T) {
	srcDir, dstDir := t.TempDir(), t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(srcDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	const root = "unosoft:alfa:kezikonyv:bruno3"
	writeFile("unosoft/alfa/kezikonyv/bruno3.html",
		`<html><head></head><body><a data-wiki-id="`+root+
			`:01_altalanos" href="./bruno3/01_altalanos.html">Child</a></body></html>`)
	writeFile("unosoft/alfa/kezikonyv/bruno3/01_altalanos/01_resz.html",
		`<html><head></head><body>Leaf</body></html>`)
	writeFile("unosoft/alfa/kezikonyv/bruno3/01_altalanos.html",
		`<html><head></head><body><a data-wiki-id="`+root+
			`:01_altalanos:01_resz" href="./01_altalanos/01_resz.html">Leaf</a></body></html>`)

	if err := Convert(context.Background(), srcDir, dstDir, ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".html", "01.html", "01.01.html"} {
		if _, err := os.Stat(filepath.Join(dstDir, name)); err != nil {
			t.Errorf("missing output %s: %v", name, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dstDir, "01.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `href="./01.01.html"`) {
		t.Errorf("link not rewritten to flat form: %s", b)
	}
}

func TestConvertFlatSource(t *testing.T) {
	srcDir, dstDir := t.TempDir(), t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\nfake")
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	sum := sha256.Sum256(png)
	imageName := base64.URLEncoding.EncodeToString(sum[:]) + ".png"

	writeFile := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(srcDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(".html", `<html><head><meta http-equiv="Content-Type" content="text/html; charset=UTF-8" /></head>`+
		`<body><a data-wiki-id="wiki:01_a" href="./01.html">Child</a></body></html>`)
	writeFile("01.html", `<html><head>`+
		`<meta http-equiv="Content-Type" content="text/html; charset=UTF-8" />`+
		`<meta http-equiv="Content-Type" content="text/html; charset=UTF-8"/>`+
		`</head><body><a data-wiki-id="wiki:01_a:02_b" href="./01.02.html">Leaf</a>`+
		`<img class="media" src="`+dataURL+`"></body></html>`)
	writeFile("01.02.html", `<html><head></head><body>Leaf</body></html>`)
	writeFile("index.html", `<html><body><ul>`+
		`<li><a href="./01.html">Child Title</a></li>`+
		`<li><a href="./01.02.html">Leaf Title</a></li>`+
		`</ul></body></html>`)

	if err := Convert(context.Background(), srcDir, dstDir, ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".html", "01.html", "01.02.html", "index.html", imageName} {
		if _, err := os.Stat(filepath.Join(dstDir, name)); err != nil {
			t.Errorf("missing output %s: %v", name, err)
		}
	}
	child, err := os.ReadFile(filepath.Join(dstDir, "01.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(child), `http-equiv="Content-Type"`) != 1 {
		t.Errorf("duplicate Content-Type metas in converted page:\n%s", child)
	}
	if !strings.Contains(string(child), `href="./01.02.html"`) {
		t.Errorf("flat link not preserved:\n%s", child)
	}
	if !strings.Contains(string(child), `src="./`+imageName+`"`) {
		t.Errorf("embedded image not extracted:\n%s", child)
	}
	index, err := os.ReadFile(filepath.Join(dstDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`href="./01.html"`, `href="./01.02.html"`, "Child Title", "Leaf Title"} {
		if !strings.Contains(string(index), want) {
			t.Errorf("index missing %q:\n%s", want, index)
		}
	}
	if strings.Contains(string(index), `href="./.html"`) {
		t.Errorf("index should not contain root entry:\n%s", index)
	}
}

func TestRelToIDEscaped(t *testing.T) {
	got, err := relToID("unosoft/alfa/bruno3/01_altal%C3%A1nos.html")
	if err != nil {
		t.Fatal(err)
	}
	if want := "unosoft:alfa:bruno3:01_altalános"; got != want {
		t.Errorf("relToID = %q, want %q", got, want)
	}
}
