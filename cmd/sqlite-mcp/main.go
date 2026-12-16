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
	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
	"github.com/bendrucker/sqlite-mcp/internal/querylog"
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
	allowSameUser := flag.Bool("allow-same-user", false, "on macOS, allow a caller without a requirement, which accepts any process running as this user (unsafe once the server holds privacy grants)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: sqlite-mcp [flags] [serve|check]\n\n  serve  listen on the configured socket (default)\n  check  snapshot every database, print their status and exit\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	cfg, err := config.Load(config.ExpandHome(*configPath))
	if err != nil {
		return fmt.Errorf("config: %w", err)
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

func serve(cfg *config.Config, cat *catalog.Catalog, allowSameUser bool) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	check, err := peerCheck(cfg.Callers, allowSameUser)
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
		Scopes:   cfg.Scopes(),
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
	ln.RejectReply = []byte(forbidden)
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

	callers := make([]string, len(cfg.Callers))
	for i, c := range cfg.Callers {
		callers[i] = c.Name
	}
	logger.Info("listening", "socket", cfg.Socket, "callers", callers, "version", version())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// forbidden answers a rejected peer, so its client can tell a refusal from a
// crash. It doesn't say which identity the server saw; the log does.
var forbidden = func() string {
	body := "this peer is not allowed\n"
	return fmt.Sprintf("HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}()

// peerCheck matches each connecting process to the first caller whose
// requirement it satisfies. On macOS any process running as this user could
// otherwise use the server's privacy grants, so a caller without a
// requirement needs -allow-same-user.
func peerCheck(callers []config.Caller, allowSameUser bool) (peercheck.Check, error) {
	rules := make([]peercheck.Rule, 0, len(callers))
	for _, c := range callers {
		if c.Requirement == "" {
			if runtime.GOOS == "darwin" && !allowSameUser {
				return nil, fmt.Errorf("caller %q has no requirement; on macOS set it to the code requirement of the client that connects (such as Tailgate's), or pass -allow-same-user to accept any process running as you", c.Name)
			}
			rules = append(rules, peercheck.Rule{Name: c.Name, Check: peercheck.SameUser})
			continue
		}
		check, err := peercheck.CodeRequirement(c.Requirement)
		if err != nil {
			return nil, fmt.Errorf("caller %q: %w", c.Name, err)
		}
		rules = append(rules, peercheck.Rule{Name: c.Name, Check: check})
	}
	return peercheck.FirstMatch(rules...), nil
}

// withPeer passes the verified peer to tool handlers as a header, replacing
// anything the client sent under that name.
func withPeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(tools.PeerHeader)
		r.Header.Del(tools.CallerHeader)
		if p, ok := peercheck.FromContext(r.Context()); ok {
			r.Header.Set(tools.PeerHeader, p.String())
			r.Header.Set(tools.CallerHeader, p.Caller)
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
