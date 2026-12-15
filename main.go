// Copyright 2026 Tamás Gulácsi.
//
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/UNO-SOFT/cli"
	dump "github.com/UNO-SOFT/dokuwiki-go/dump"
	dokuwiki "github.com/UNO-SOFT/dokuwiki-go/rest"
	"github.com/UNO-SOFT/zlog/v2"
	"github.com/go-json-experiment/json"
	"github.com/google/renameio/v2"
)

//go:embed htmldoc-data.zip
var htmldocDataZip []byte

var (
	verbose = zlog.VerboseVar(1)
	logger  = zlog.NewLogger(zlog.MaybeConsoleHandler(&verbose, os.Stderr)).SLog()
)

func main() {
	if err := Main(); err != nil {
		logger.Error("Main", "error", err)
		os.Exit(1)
	}
}

func Main() error {
	var cl dokuwiki.ClientWithResponsesInterface

	flags := flag.NewFlagSet("history", flag.ContinueOnError)
	flagFirst := flags.Int("first", 0, "skip first n items")
	pageHistoryCmd := cli.Command{Name: "history", Flags: flags,
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			req := dokuwiki.CoreGetPageHistoryJSONRequestBody{First: *flagFirst}
			for _, a := range args {
				req.Page = a
				history, err := cl.CoreGetPageHistoryWithResponse(ctx, req)
				if err == nil {
					err = dokuwiki.CheckResponse(history)
				}
				if err != nil {
					return err
				}
				logger.Info("got", "status", history.Status())
				err = json.MarshalWrite(os.Stderr, history.JSON200.Result)
				_, _ = os.Stdout.Write([]byte{'\n'})
				if err != nil {
					return err
				}
			}
			return nil
		},
	}

	pageHTMLCmd := cli.Command{Name: "html",
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			var req dokuwiki.CoreGetPageHTMLJSONRequestBody
			for _, a := range args {
				req.Page = a
				html, err := cl.CoreGetPageHTMLWithResponse(ctx, req)
				if err == nil {
					err = dokuwiki.CheckResponse(html)
				}
				if err != nil {
					return err
				}
				logger.Info("got", "status", html.Status())
				if _, err = os.Stdout.Write([]byte(html.GetJSON200().Result + "\n")); err != nil {
					return err
				}
			}
			return nil
		},
	}

	pageLinksCmd := cli.Command{Name: "links",
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			var req dokuwiki.CoreGetPageLinksJSONRequestBody
			for _, a := range args {
				req.Page = a
				links, err := cl.CoreGetPageLinksWithResponse(ctx, req)
				if err == nil {
					err = dokuwiki.CheckResponse(links)
				}
				if err != nil {
					return err
				}
				logger.Info("got", "status", links.Status())
				if err := json.MarshalWrite(os.Stdout, links.GetJSON200().Result); err != nil {
					return err
				}
				_, _ = os.Stdout.Write([]byte{'\n'})
			}
			return nil
		},
	}

	pageInfoCmd := cli.Command{Name: "info",
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			var req dokuwiki.CoreGetPageInfoJSONRequestBody
			for _, a := range args {
				req.Page = a
				info, err := cl.CoreGetPageInfoWithResponse(ctx, req)
				if err == nil {
					err = dokuwiki.CheckResponse(info)
				}
				if err != nil {
					return err
				}
				logger.Info("got", "status", info.Status())
				if err := json.MarshalWrite(os.Stdout, info.GetJSON200().Result); err != nil {
					return err
				}
				_, _ = os.Stdout.Write([]byte{'\n'})
			}
			return nil
		},
	}

	recentCmd := cli.Command{Name: "recent",
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			var t time.Time
			if len(args) != 0 {
				var err error
				if t, err = time.Parse(time.RFC3339, args[0]); err != nil {
					return err
				}
			}
			{
				var req dokuwiki.CoreGetRecentPageChangesJSONRequestBody
				if !t.IsZero() {
					req.Timestamp = int(t.Unix())
				}
				info, err := cl.CoreGetRecentPageChangesWithResponse(ctx, req)
				if err == nil {
					err = dokuwiki.CheckResponse(info)
				}
				if err != nil {
					return err
				}
				logger.Info("got", "status", info.Status())
				json.MarshalWrite(os.Stdout, info.GetJSON200().Result)
				os.Stdout.Write([]byte{'\n'})
			}
			{
				var req dokuwiki.CoreGetRecentMediaChangesJSONRequestBody
				if !t.IsZero() {
					req.Timestamp = int(t.Unix())
				}
				info, err := cl.CoreGetRecentMediaChangesWithResponse(ctx, req)
				if err == nil {
					err = dokuwiki.CheckResponse(info)
				}
				if err != nil {
					return err
				}
				logger.Info("got", "status", info.Status())
				json.MarshalWrite(os.Stdout, info.GetJSON200().Result)
			}
			os.Stdout.Write([]byte{'\n'})
			return nil
		},
	}

	var wikiURL string

	//
	// WARNING: htmldoc does not handle inline images larger than a fiew kiB!
	//
	flags = flag.NewFlagSet("htmldoc", flag.ContinueOnError)
	flagHtmldocDest := flags.String("outfile", "", "destination directory")
	flagHtmldocEncoding := flags.String("charset", "utf-8", "charset to use")
	flagHtmldocMaxWidth := flags.Int("browserwidth", 1024, "page max width in pixels")

	htmldocCmd := cli.Command{Name: "htmldoc", Flags: flags,
		FlagConfigs: []cli.FlagConfig{{Name: "outfile", Short: "f"}},
		Summary:     "call htmldoc",
		Exec: func(ctx context.Context, state *cli.State) error {
			files, err := htmldocInputs(state.Args)
			if err != nil {
				return err
			}
			return runHtmldoc(ctx, *flagHtmldocDest, *flagHtmldocEncoding, *flagHtmldocMaxWidth, files)
		},
	}

	flags = flag.NewFlagSet("dump", flag.ContinueOnError)
	flagDumpDest := flags.String("output", "", "destination directory")
	flagDumpForce := flags.Bool("force", false, "force download")
	flagDumpSeparateImages := flags.Bool("separate-images", false, "do not embed images")
	flagDumpMaxWidth := flags.Int("max-width", 0, "page max width in pixels")
	flagDumpHtmldoc := flags.Bool("htmldoc", false, "use htmldoc to generate a PDF")
	flagDumpEncoding := flags.String("encoding", "utf-8", "charset to use")
	flagDumpKeepTemp := flags.Bool("keep-tmp", false, "keep temporary directories")
	flagDumpFlat := flags.Bool("flat", false, "flat, no directory hierarchy")
	flagDumpConcurrency := flags.Int("concurrency", -1, "concurrency")
	dumpCmd := cli.Command{Name: "dump", Flags: flags,
		FlagConfigs: []cli.FlagConfig{
			{Name: "output", Short: "o"},
			{Name: "force", Short: "f"},
			{Name: "keep-tmp", Short: "x"},
		},
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			destDir := *flagDumpDest
			var htmldoc, dataDir string
			deferRemove := func(dir string) {
				if *flagDumpKeepTemp {
					logger.Warn("keep", "dir", dir)
				} else {
					_ = os.RemoveAll(dir)
				}
			}

			if !*flagDumpHtmldoc && strings.HasSuffix(*flagDumpDest, ".pdf") {
				*flagDumpHtmldoc = true
			}

			if *flagDumpHtmldoc {
				*flagDumpSeparateImages = true
				if *flagDumpMaxWidth == 0 {
					*flagDumpMaxWidth = 1024
				}

				var err error
				if destDir, err = os.MkdirTemp("", "dokuwiki-go-*"); err != nil {
					return err
				}
				defer deferRemove(destDir)
				if htmldoc, dataDir, err = mkHtmldocDataDir(ctx); err != nil {
					return err
				}
				defer deferRemove(dataDir)
			}

			d, err := dump.NewWithClient(cl, wikiURL, destDir, *flagDumpForce, !*flagDumpSeparateImages)
			if err != nil {
				return err
			}
			// logger.Info("dumper", "dumper", fmt.Sprintf("%#v", d))
			d.MaxWidth(*flagDumpMaxWidth)
			d.Encoding(*flagDumpEncoding)
			d.Flat(*flagDumpFlat)
			d.Concurrency(*flagDumpConcurrency)
			// logger.Info("dumper", "dumper", fmt.Sprintf("%#v", d))

			var elts []dump.Element
			for _, a := range args {
				ee, err := d.Dump(ctx, a)
				for _, e := range ee {
					if i, ok := slices.BinarySearchFunc(elts, e, func(a, b dump.Element) int { return strings.Compare(a.ID, b.ID) }); !ok {
						elts = slices.Insert(elts, i, e)
					}
				}
				if err != nil && !errors.Is(err, dokuwiki.ErrNotFound) {
					return err
				}
			}
			fh, err := renameio.NewPendingFile(filepath.Join(
				destDir, "index.html",
			), renameio.WithPermissions(0644))
			if err != nil {
				return err
			}
			defer fh.Cleanup()
			if err = dump.WriteIndex(fh, nil, elts); err != nil {
				return err
			}
			if err = fh.CloseAtomicallyReplace(); err != nil || !*flagDumpHtmldoc {
				return err
			}

			if *flagDumpDest == "" {
				*flagDumpDest = "-"
			}
			args = append(make([]string, 0, 10+len(elts)),
				"--datadir", dataDir,
				"--charset", *flagDumpEncoding,
				"--browserwidth", strconv.Itoa(*flagDumpMaxWidth),
				"-t", "pdf14",
				"-f", *flagDumpDest,
			)
			for _, e := range elts {
				if e.ID == "" {
					continue
				}
				args = append(args, filepath.Join(destDir, e.FileName()))
			}
			cmd := exec.CommandContext(ctx, htmldoc, args...)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			return cmd.Run()
		},
	}

	flags = flag.NewFlagSet("convert", flag.ContinueOnError)
	flagConvertOutput := flags.String("output", "", "destination directory (or .pdf file with -htmldoc)")
	flagConvertRoot := flags.String("root", "", "root wiki page ID for a hierarchical dump (default: deduced from the dumped pages)")
	flagConvertHtmldoc := flags.Bool("htmldoc", false, "use htmldoc to generate a PDF")
	convertCmd := cli.Command{Name: "convert", Flags: flags,
		FlagConfigs: []cli.FlagConfig{{Name: "output", Short: "o"}},
		Summary:     "convert a hierarchical or flat dump to flat htmldoc input",
		Usage:       "convert -o OUT [-htmldoc] [-root PAGE] INDIR [PAGE]",
		Exec: func(ctx context.Context, state *cli.State) error {
			args := state.Args
			if len(args) < 1 || len(args) > 2 {
				return errors.New("convert: usage: convert -o OUT [-htmldoc] [-root PAGE] INDIR [PAGE]")
			}
			srcDir := args[0]
			root := *flagConvertRoot
			if len(args) == 2 {
				if root != "" {
					return errors.New("convert: root page ID specified twice")
				}
				root = args[1]
			}
			if *flagConvertOutput == "" {
				return errors.New("convert: output required (-o)")
			}
			destDir := *flagConvertOutput
			if !*flagConvertHtmldoc && strings.HasSuffix(destDir, ".pdf") {
				*flagConvertHtmldoc = true
			}
			if *flagConvertHtmldoc {
				var err error
				if destDir, err = os.MkdirTemp("", "dokuwiki-go-convert-*"); err != nil {
					return err
				}
				defer os.RemoveAll(destDir)
			}
			if err := dump.Convert(ctx, srcDir, destDir, root); err != nil {
				return err
			}
			if !*flagConvertHtmldoc {
				return nil
			}
			files, err := htmldocInputs([]string{destDir})
			if err != nil {
				return err
			}
			return runHtmldoc(ctx, *flagConvertOutput, "utf-8", 1024, files)
		},
	}

	JP := func(dest *string, baseURL, path string) *string {
		var err error
		if *dest, err = url.JoinPath(baseURL, path); err != nil {
			panic(err)
		}
		return dest
	}

	flags = flag.NewFlagSet("dokuwiki", flag.ContinueOnError)
	flagApiEnvKeyName := flags.String("api-key-env-name", "DOKUWIKI_API_KEY", "environment variable name")
	flags.Var(&verbose, "verbose", "verbose logging")
	flagBase := flags.String("base", "https://wiki.unosoft.hu", "DokuWiki base URL")
	flagRPC := JP(flags.String("rpc", "", "DokuWiki RPC URL"), *flagBase, "/lib/exe/jsonrpc.php")
	flags.StringVar(&wikiURL, "wiki", "", "DokuWiki URL")
	JP(&wikiURL, *flagBase, "/doku.php")
	app := cli.Command{Name: "dokuwiki", Flags: flags,
		FlagConfigs: []cli.FlagConfig{{Name: "verbose", Short: "v"}},
		Usage:       "May need the @remoteapi group permission!",
		SubCommands: []*cli.Command{
			&pageHistoryCmd, &pageHTMLCmd, &pageLinksCmd, &pageInfoCmd,
			&dumpCmd, &convertCmd,
			&recentCmd, &htmldocCmd,
		},
		Exec: func(ctx context.Context, state *cli.State) error {
			return nil
		},
	}
	if err := cli.Parse(&app, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			cli.PrintHelp(os.Stderr, &app)
			return nil
		}
		return err
	}

	var err error
	if cl, err = dump.NewClient(*flagRPC, os.Getenv(*flagApiEnvKeyName)); err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return cli.Run(zlog.NewSContext(ctx, logger), &app, nil)
}

func mkHtmldocDataDir(ctx context.Context) (htmldoc, dataDir string, err error) {
	if err := func() error {
		htmldoc, _ = exec.LookPath("htmldoc")
		if htmldoc != "" {
			const defaultDataDir = "/usr/local/share/htmldoc"
			if _, err := os.Stat(filepath.Join(defaultDataDir, "fonts")); err == nil {
				dataDir = defaultDataDir
			}
		}
		if htmldoc == "" || dataDir == "" {
			if dataDir, err = os.MkdirTemp("", "htmldoc-datadir-*"); err != nil {
				return err
			}
			zr, err := zip.NewReader(bytes.NewReader(htmldocDataZip), int64(len(htmldocDataZip)))
			if err != nil {
				return err
			}
			if err = os.CopyFS(dataDir, zr); err != nil {
				return err
			}
			if htmldoc == "" {
				htmldoc = filepath.Join(dataDir, "htmldoc")
			}
		}
		return nil
	}(); err != nil {
		os.RemoveAll(dataDir)
		return "", "", err
	}
	return htmldoc, dataDir, nil
}
