// Command sqlite-mcp serves read-only snapshots of local app databases over
// MCP on a Unix socket.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bendrucker/sqlite-mcp/internal/catalog"
	"github.com/bendrucker/sqlite-mcp/internal/config"
	"github.com/bendrucker/sqlite-mcp/internal/pack"
	"github.com/bendrucker/sqlite-mcp/internal/packcheck"
	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
	"github.com/bendrucker/sqlite-mcp/internal/querylog"
	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
	"github.com/bendrucker/sqlite-mcp/internal/tools"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sqlite-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "~/.config/sqlite-mcp/config.toml", "configuration file")
	allowSameUser := flag.Bool("allow-same-user", false, "on macOS, accept any process running as this user instead of checking peer_requirement (unsafe once the server holds privacy grants)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: sqlite-mcp [flags] [serve|check]\n       sqlite-mcp check-pack [-db path] dir\n\n"+
			"  serve       listen on the configured socket (default)\n"+
			"  check       snapshot every database, print their status and exit\n"+
			"  check-pack  apply the view pack in dir to its testdata fixture, or to the\n"+
			"              database at -db, and check that requires covers every read\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.Arg(0) == "check-pack" {
		return checkPack(flag.Args()[1:])
	}

	cfg, err := config.Load(config.ExpandHome(*configPath))
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := sandbox.SetHeapLimit(cfg.HeapLimit); err != nil {
		return err
	}
	cat := catalog.New(cfg.Databases)
	defer cat.Close()

	switch cmd := flag.Arg(0); cmd {
	case "check":
		return check(cat)
	case "", "serve":
		return serve(cfg, cat, *allowSameUser)
	default:
		flag.Usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func check(cat *catalog.Catalog) error {
	statuses := cat.RefreshAll(context.Background())
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(statuses); err != nil {
		return err
	}
	for _, s := range statuses {
		if s.Error != "" {
			return errors.New("one or more databases could not be read")
		}
	}
	return nil
}

func checkPack(args []string) error {
	fs := flag.NewFlagSet("check-pack", flag.ContinueOnError)
	db := fs.String("db", "", "database to check against instead of the pack's testdata fixture; it is copied, never opened in place")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: sqlite-mcp check-pack [-db path] dir")
	}
	p, err := pack.Load(fs.Arg(0))
	if err != nil {
		return err
	}
	path := *db
	if path != "" {
		if path, err = config.Resolve(config.ExpandHome(path)); err != nil {
			return err
		}
	}
	report, err := packcheck.Check(context.Background(), p, path)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return err
	}
	if !report.OK() {
		return fmt.Errorf("pack %s failed its check", p.Name)
	}
	return nil
}

func serve(cfg *config.Config, cat *catalog.Catalog, allowSameUser bool) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	check, err := peerCheck(cfg.PeerRequirement, allowSameUser)
	if err != nil {
		return err
	}

	qlog, err := openLog(cfg.QueryLog)
	if err != nil {
		return fmt.Errorf("query log: %w", err)
	}
	defer qlog.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	for _, s := range cat.RefreshAll(ctx) {
		attrs := []any{"db", s.Name, "path", s.Path}
		if s.Error != "" {
			logger.Warn("database unavailable", append(attrs, "error", s.Error)...)
			continue
		}
		logger.Info("database ready", append(attrs, "took_ms", s.TookMillis)...)
		if s.Pack != nil && s.Pack.Error != "" {
			logger.Warn("pack failed", "db", s.Name, "pack", s.Pack.Name, "error", s.Pack.Error)
		}
		for _, v := range s.Views {
			if v.Error != "" {
				logger.Warn("view failed", "db", s.Name, "view", v.Name, "error", v.Error)
			}
		}
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "sqlite-mcp", Version: version()}, nil)
	(&tools.Tools{
		Catalog:  cat,
		Log:      qlog,
		Timeout:  cfg.QueryTimeout.Duration,
		MaxRows:  cfg.MaxRows,
		MaxBytes: cfg.MaxBytes,
	}).Register(server)

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:             true,
		JSONResponse:          true,
		MaxRequestBodyBytes:   1 << 20,
		CrossOriginProtection: http.NewCrossOriginProtection(),
		Logger:                logger,
	})

	ln, err := peercheck.Listen(cfg.Socket, check, func(err error) {
		logger.Warn("rejected connection", "error", err)
	})
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer os.Remove(cfg.Socket)

	srv := &http.Server{
		Handler:           withPeer(handler),
		ConnContext:       peercheck.ConnContext,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()

	logger.Info("listening", "socket", cfg.Socket, "peer_requirement", cfg.PeerRequirement, "version", version())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// peerCheck picks how connecting processes are checked. On macOS any process
// running as this user could otherwise use the server's privacy grants, so it
// needs a code requirement unless the caller opts out knowingly.
func peerCheck(requirement string, allowSameUser bool) (peercheck.Check, error) {
	switch {
	case requirement != "" && allowSameUser:
		return nil, errors.New("peer_requirement and -allow-same-user cannot be used together")
	case requirement != "":
		return peercheck.CodeRequirement(requirement)
	case runtime.GOOS == "darwin" && !allowSameUser:
		return nil, errors.New("on macOS, set peer_requirement to the code requirement of the client that connects (such as Tailgate's), or pass -allow-same-user to accept any process running as you")
	default:
		return peercheck.SameUser, nil
	}
}

// withPeer passes the verified peer to tool handlers as a header, replacing
// anything the client sent under that name.
func withPeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(tools.PeerHeader)
		if p, ok := peercheck.FromContext(r.Context()); ok {
			r.Header.Set(tools.PeerHeader, p.String())
		}
		next.ServeHTTP(w, r)
	})
}

func openLog(path string) (*querylog.Logger, error) {
	if path == "" {
		return nil, nil
	}
	return querylog.Open(path, querylog.DefaultMaxSize)
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "devel"
}
