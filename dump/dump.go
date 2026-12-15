// Copyright 2026 Tamás Gulácsi.
//
// SPDX-License-Identifier: AGPL-3.0

package dump

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	dokuwiki "github.com/UNO-SOFT/dokuwiki-go/rest"
	"github.com/UNO-SOFT/zlog/v2"
	"github.com/google/renameio/v2"

	"golang.org/x/sync/errgroup"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
)

type (
	visitor struct {
		cl       dokuwiki.ClientWithResponsesInterface
		base     *url.URL
		root     string
		maxWidth int
		flat     bool
	}
	dumper struct {
		encoding    encoding.Encoding
		destDir     string
		concurrency int
		visitor
		force, embedImages bool
	}

	Element struct {
		visitor   *visitor
		HTML      string
		ID, Title string
		Children  []string
		Revision  int
		href      string
	}
)

// MaxWidth sets the maximum image width.
func (v *visitor) MaxWidth(maxWidth int) *visitor {
	v.maxWidth = maxWidth
	return v
}

// MaxWidth sets the maximum image width.
func (d *dumper) MaxWidth(maxWidth int) *dumper {
	d.visitor.MaxWidth(maxWidth)
	return d
}

func (d *dumper) Concurrency(concurrency int) *dumper {
	d.concurrency = concurrency
	return d
}

// DestDir sets the destination directory.
func (d *dumper) DestDir(destDir string) *dumper {
	d.destDir = destDir
	return d
}

func (d *dumper) Flat(flat bool) *dumper {
	d.visitor.flat = flat
	return d
}

// Client sets the client.
func (d *dumper) Client(cl dokuwiki.ClientWithResponsesInterface) *dumper {
	d.cl = cl
	return d
}

// EmbedImages sets whether we should embed the images.
func (d *dumper) EmbedImages(embed bool) *dumper {
	d.embedImages = embed
	return d
}

// Encoding sets the encoding of which the dumped HTML files are written.
func (d *dumper) Encoding(enc string) *dumper {
	enc = strings.ToLower(strings.TrimSpace(enc))
	if enc == "" || enc == "utf8" || enc == "utf-8" {
		d.encoding = nil
	} else {
		var err error
		if d.encoding, err = htmlindex.Get(enc); err != nil {
			panic(err)
		}
	}
	return d
}

func New(wikiURL, destDir, token string, force, embedImages bool) (*dumper, error) {
	wikiURL = strings.TrimSuffix(wikiURL, "/doku.php")
	cl, err := NewClient(wikiURL, token)
	if err != nil {
		return nil, err
	}
	v, err := NewVisitor(cl, wikiURL+"/doku.php")
	if err != nil {
		return nil, err
	}
	return NewDumper(v, destDir, force, embedImages)
}

func NewClient(wikiURL, token string) (*dokuwiki.ClientWithResponses, error) {
	return dokuwiki.NewClientWithResponses(wikiURL,
		dokuwiki.WithRequestEditorFn(func(ctx context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-DokuWiki-Token", token) // Alternative if Auth header is stripped somewhere
			req.Header.Set("Accept", "application/json")
			logger := zlog.SFromContext(ctx)
			if logger.Enabled(ctx, slog.LevelDebug) {
				b, err := httputil.DumpRequestOut(req, true)
				io.WriteString(os.Stderr, "\nvvvvvv\n")
				os.Stderr.Write(b)
				io.WriteString(os.Stderr, "\n^^^^^^\n")
				return err
			}
			return nil
		}),
	)
}

func NewWithClient(cl dokuwiki.ClientWithResponsesInterface, wikiURL, destDir string, force, embedImages bool) (*dumper, error) {
	v, err := NewVisitor(cl, wikiURL)
	if err != nil {
		return nil, err
	}
	return NewDumper(v, destDir, force, embedImages)
}

func NewVisitor(cl dokuwiki.ClientWithResponsesInterface, wikiURL string) (*visitor, error) {
	base, err := url.Parse(wikiURL)
	if err != nil {
		return nil, err
	}
	return &visitor{cl: cl, base: base}, nil
}

func NewDumper(v *visitor, destDir string, force, embedImages bool) (*dumper, error) {
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return nil, err
	}
	return &dumper{
		visitor: *v, destDir: destDir,
		force: force, embedImages: embedImages,
	}, nil
}

func (v *visitor) Get(ctx context.Context, a string) (Element, error) {
	elt, err := v.GetInfo(ctx, a)
	if err != nil {
		return elt, err
	}
	r, err := elt.GetHTML(ctx)
	if err != nil {
		return elt, err
	}
	err = elt.ParseHTML(ctx, r, "")
	return elt, err
}

// curl -X POST "https://wiki.unosoft.hu/lib/exe/jsonrpc.php/core.getPageInfo" -H "content-type: application/json" -d '{ "page": "unosoft:alfa:kezikonyv:bruno3"}' -H authorization:"Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpc3MiOiJkb2t1d2lraSIsInN1YiI6Imtlemlrb255diIsImlhdCI6MTc4NTc2OTE4OH0=.XvvkVitAGeoHoeAzrVoN11fVPNYL2nALDtz33sRfS8A="

func (v *visitor) GetInfo(ctx context.Context, a string) (Element, error) {
	resp, err := v.cl.CoreGetPageInfoWithResponse(ctx, dokuwiki.CoreGetPageInfoJSONRequestBody{
		Page: a,
	})
	if err == nil {
		err = dokuwiki.CheckResponse(resp)
	}
	if err != nil {
		return Element{}, err
	}
	result := resp.GetJSON200().Result
	return Element{visitor: v, ID: result.Id, Title: result.Title, Revision: result.Revision}, nil
}

func (elt *Element) GetHTML(ctx context.Context) (io.Reader, error) {
	logger := zlog.SFromContext(ctx).With("id", elt.ID)
	logger.Info("download", "title", elt.Title)
	resp, err := elt.visitor.cl.CoreGetPageHTMLWithResponse(ctx, dokuwiki.CoreGetPageHTMLJSONRequestBody{Page: elt.ID})
	if err == nil {
		err = dokuwiki.CheckResponse(resp)
	}
	if err != nil {
		return nil, err
	}
	return strings.NewReader(resp.GetJSON200().Result), nil
}

func (elt *Element) ParseHTML(ctx context.Context, r io.Reader, imagesDir string) error {
	logger := zlog.SFromContext(ctx).With("id", elt.ID)
	doc, err := goquery.NewDocumentFromReader(r)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	var errs []error
	doc.Find("a[data-wiki-id]").Each(func(_ int, sel *goquery.Selection) {
		a, ok := sel.Attr("data-wiki-id")
		if !ok {
			errs = append(errs, fmt.Errorf("no data-wiki-id: %v", sel))
		}
		elt.Children = append(elt.Children, a)
		sel.SetAttr("href", elt.RelHRef(a))
	})
	dir := filepath.Join(imagesDir, path.Dir(elt.FileName()))
	if err := os.MkdirAll(dir, 0755); err != nil {
		logger.Error("create images", "dir", dir)
	}
	var cwd string
	maxWidth := elt.visitor.maxWidth
	var buf, sty strings.Builder
	hsh := sha256.New()
	doc.Find("img.media").Each(func(_ int, sel *goquery.Selection) {
		if err := func() error {
			src, ok := sel.Attr("src")
			if !ok {
				logger.Warn("no src", "at", sel)
				return nil
			} else if strings.HasPrefix(src, "data:") {
				return nil
			}
			logger.Debug("download", "src", src)
			ref, err := url.Parse(src)
			if err != nil {
				return fmt.Errorf("resolve %s: %w", src, err)
			}

			// width, height to style
			var width int64
			if _, ok := sel.Attr("style"); !ok {
				q := ref.Query()
				sty.Reset()
				for _, k := range []string{"width", "height"} {
					if s := q.Get(k[:1]); s != "" {
						sty.WriteString(k)
						sty.WriteString(": ")
						sty.WriteString(s)
						sty.WriteString("; ")
						if maxWidth > 0 && k == "width" {
							width, _ = strconv.ParseInt(s, 10, 32)
						}
					}
				}
				sel.SetAttr("style", sty.String())
			}

			// Limit WIDTH for HTMLDOC
			if maxWidth > 0 { //HTMLDOC
				if width == 0 {
					if s, ok := sel.Attr("width"); ok {
						width, _ = strconv.ParseInt(s, 10, 32)
					}
				}
				if width > int64(maxWidth) {
					sel.SetAttr("WIDTH", "100%")
				}
			}

			want := elt.visitor.base.ResolveReference(ref).String()
			req, err := http.NewRequestWithContext(ctx, "GET", want, nil)
			if err != nil {
				return fmt.Errorf("NewRequest(%s): %w", want, err)
			}
			resp, err := elt.visitor.cl.(dokuwiki.HttpRequestDoer).Do(req)
			if err != nil {
				return fmt.Errorf("Do(%s): %w", want, err)
			}
			defer resp.Body.Close()
			ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if imagesDir == "" {
				buf.Reset()
				if err = dataURL(&buf, resp.Body, ct); err != nil {
					return err
				}
				sel.SetAttr("src", buf.String())
			} else {
				_, ext, _ := strings.Cut(ct, "/")
				fh, err := os.CreateTemp(dir, "img-*."+ext)
				if err != nil {
					if cwd == "" {
						cwd, _ = os.Getwd()
					}
					return fmt.Errorf("CreateTemp@%s(%s): %w", cwd, dir, err)
				}
				// logger.Warn("tmp", "file", fh.Name())
				hsh.Reset()
				if _, err = io.Copy(io.MultiWriter(fh, hsh), resp.Body); err != nil {
					err = fmt.Errorf("copy to %s: %w", fh.Name(), err)
				}
				if closeErr := fh.Close(); closeErr != nil && err == nil {
					err = closeErr
				}
				if err != nil {
					_ = os.Remove(fh.Name())
					return err
				}
				bn := base64.URLEncoding.EncodeToString(hsh.Sum(nil)) + "." + ext
				src, dst := fh.Name(), filepath.Join(filepath.Dir(fh.Name()), bn)
				// logger.Warn("mv", "src", src, "dst", dst)
				if err = os.Rename(src, dst); err != nil {
					return fmt.Errorf("mv %s %s: %w", src, dst, err)
				}
				sel.SetAttr("src", "./"+bn)
			}
			return nil
		}(); err != nil {
			logger.Error("sel", "error", err)
			errs = append(errs, err)
		}
	})
	if elt.HTML, err = doc.Html(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

const metaCT = `<meta http-equiv="Content-Type" content="text/html; charset=UTF-8" />` + "\n"

// Dump pages, recursively.
func (d *dumper) Dump(ctx context.Context, a string) ([]Element, error) {
	logger := zlog.SFromContext(ctx)
	var elts []Element
	addPrefix := func(s string) []byte {
		s = strings.TrimPrefix(s, "<html>")
		const prefix = "<!DOCTYPE html>\n"
		const head, body = "<head>", "<body>"
		var buf bytes.Buffer
		buf.Grow(len(prefix) + 2*len(head) + 1 + len(metaCT) + len(s))
		if !strings.HasPrefix(s, prefix[:len(prefix)-1]) {
			buf.WriteString(prefix)
		}
		if i := strings.Index(s, head); i < 0 {
			if i := strings.Index(s, body); i >= 0 {
				buf.WriteString(s[:i])
				s = s[i:]
				buf.WriteString(head)
				buf.WriteString(metaCT)
				buf.WriteString("</head>")
			}
		} else {
			i += len(head)
			buf.WriteString(s[:i])
			s = s[i:]
			buf.WriteString(metaCT)
		}
		buf.WriteString(s)
		return buf.Bytes()
	}
	transform := func(s string) []byte { return addPrefix(s) }
	if d.encoding == nil {
		d.encoding = encoding.Replacement
	}
	if d.encoding != nil {
		enc := encoding.HTMLEscapeUnsupported(d.encoding.NewEncoder())
		transform = func(s string) []byte {
			b, err := enc.Bytes(addPrefix(s))
			if err != nil {
				panic(fmt.Errorf("%q: %w", s, err))
			}
			return b
		}
	}
	d2 := *d
	if d2.flat {
		d2.root = a
	} else {
		d2.root = ""
	}
	err := d2.Walk(ctx, func(ctx context.Context, elt Element, err error) error {
		if err != nil {
			logger.Warn("walk", "error", err)
			return nil
		}
		if strings.Contains(elt.ID, ":archiv") {
			return nil
		}
		// oldPrefix := elt.HTML[:min(64, len(elt.HTML))]
		fn := filepath.Join(d.destDir, elt.FileName())
		if err := os.MkdirAll(filepath.Dir(fn), 0775); err != nil {
			logger.Error("create dest", "dir", filepath.Dir(fn))
		}

		eltHTML := transform(elt.HTML)
		err = renameio.WriteFile(fn, eltHTML, 0644)
		logger.Info("Walk", "id", elt.ID,
			// "old", oldPrefix, "new", string(eltHTML[:min(128, len(eltHTML))]),
			"error", err)
		elt.HTML = ""
		elts = append(elts, elt)
		return err
	}, a)
	return elts, err
}

func (e *Element) HRef() string {
	// TODO
	if e.href != "" {
		return e.href
	}
	if e.visitor != nil && e.visitor.flat {
		return "./" + id2ref(mkod(strings.TrimPrefix(e.ID, e.visitor.root)))
	}
	return "./" + id2ref(e.ID)
}
func (e *Element) FileName() string { return filepath.FromSlash(e.HRef()) }
func (e *Element) RelHRef(targetID string) string {
	if e.visitor != nil && e.visitor.flat {
		return "./" + id2ref(mkod(strings.TrimPrefix(targetID, e.visitor.root)))
	}
	me := strings.Split(e.ID, ":") // ["unosoft","alfa","kezikonyv","bruno3"]
	if len(me) > 1 {
		me = me[:len(me)-1]
	}
	ot := strings.Split(targetID, ":") // ["unosoft","alfa","kezikonyv","bruno3","09_giro"]
	for i := 0; i < len(me); i++ {
		if len(ot) <= i || ot[i] != me[i] {
			break
		}
		me, ot = me[1:], ot[1:]
		i--
	}
	if len(me) == 0 {
		return "./" + id2ref(strings.Join(ot, ":"))
	}
	pre := make([]string, 0, len(me))
	for range len(me) {
		pre = append(pre, "..")
	}
	// []
	// ["09_giro"]
	return id2ref(strings.Join(append(pre, ot...), ":"))
}

func id2ref(id string) string {
	parts := make([]string, 0, strings.Count(id, ":"))
	for p := range strings.SplitSeq(id+".html", ":") {
		parts = append(parts, template.URLQueryEscaper(p))
	}
	return path.Join(parts...)
}

// https://developer.mozilla.org/en-US/docs/Web/URI/Reference/Schemes/data
// data:[<media-type>][;base64],<data>
func dataURL(w io.Writer, r io.Reader, mediaType string) error {
	if _, err := fmt.Fprintf(w, "data:%s;base64,", mediaType); err != nil {
		return err
	}
	enc := base64.NewEncoder(base64.StdEncoding, w)
	if _, err := io.Copy(enc, r); err != nil {
		return err
	}
	return enc.Close()
}

var ErrSkip = errors.New("skip")

func (d *dumper) Walk(
	ctx context.Context,
	walk func(context.Context, Element, error) error,
	root ...string,
) error {
	logger := zlog.SFromContext(ctx)
	var todoMu sync.Mutex
	todo := [][]string{root}
	seen := make(map[string]struct{})
	for {
		logger.Debug("todo", "todo", todo, "length", len(todo))
		todoMu.Lock()
		if len(todo) == 0 {
			todoMu.Unlock()
			break
		}
		args := todo[0]
		todo = todo[1:]
		todoMu.Unlock()
		var dd string
		if !d.embedImages {
			dd = d.destDir
		}

		concurrency := d.concurrency
		if concurrency <= 0 {
			concurrency = runtime.GOMAXPROCS(-1)
		}
		grp, ctx := errgroup.WithContext(ctx)
		grp.SetLimit(concurrency)
		for _, a := range args {
			if _, ok := seen[a]; ok {
				logger.Info("seen", "a", a)
				continue
			}
			seen[a] = struct{}{}

			grp.Go(func() error {
				logger := logger.With("id", a)
				elt, err := d.visitor.GetInfo(ctx, a)
				if err != nil {
					if errors.Is(err, dokuwiki.ErrNotFound) {
						logger.Warn("not found", "error", err)
						return nil
					}
					logger.Error("GetInfo", "a", a, "error", err)
					return err
				}

				fn := filepath.Join(d.destDir, elt.FileName())
				var body io.Reader
				if !d.force && elt.Revision != 0 {
					if fh, err := os.Open(fn); err == nil {
						defer fh.Close()
						if fi, err := fh.Stat(); err == nil &&
							fi.Size() != 0 &&
							fi.ModTime().After(time.Unix(int64(elt.Revision), 0)) {
							logger.Info("skip already fresh", "file", fn,
								"revision", elt.Revision,
								"mtime", fi.ModTime().Unix(),
								"force", d.force)
							body = fh
						} else {
							_ = fh.Close()
						}
					}
				}

				if body == nil {
					if body, err = elt.GetHTML(ctx); err != nil {
						logger.Error("GetHTML", "error")
						return err
					}
				}
				if err = elt.ParseHTML(ctx, body, dd); err != nil {
					logger.Error("ParseHTML", "error", err)
					return err
				}
				if err = walk(ctx, elt, err); err != nil {
					if errors.Is(err, ErrSkip) {
						logger.Info("skip")
						return nil
					}
					logger.Error("walk", "error", err)
					return err
				}
				if len(elt.Children) != 0 {
					logger.Info("have", "children", elt.Children)
					todoMu.Lock()
					todo = append(todo, elt.Children)
					todoMu.Unlock()
					// } else {
					// 	logger.Debug("leaf", "elt", elt)
				}
				return nil
			})
		}
		if err := grp.Wait(); err != nil {
			return err
		}
	}
	return nil
}

func mkod(id string) string {
	if id == "" {
		return ""
	}
	var buf strings.Builder
	for p := range strings.SplitSeq(id, ":") {
		if buf.Len() != 0 {
			buf.WriteByte('.')
		}
		if len(p) >= 2 && '0' <= p[0] && p[0] <= '9' && '0' <= p[1] && p[1] <= '9' {
			buf.WriteString(p[:2])
		} else {
			buf.WriteString(p)
		}
	}
	return buf.String()
}
