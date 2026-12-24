// Command sqlite-mcp serves read-only snapshots of local app databases over
// MCP on a Unix socket and, on macOS, over XPC.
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
	"path/filepath"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bendrucker/sqlite-mcp/internal/catalog"
	"github.com/bendrucker/sqlite-mcp/internal/config"
	"github.com/bendrucker/sqlite-mcp/internal/launchd"
	"github.com/bendrucker/sqlite-mcp/internal/pack"
	"github.com/bendrucker/sqlite-mcp/internal/packcheck"
	"github.com/bendrucker/sqlite-mcp/internal/peercheck"
	"github.com/bendrucker/sqlite-mcp/internal/querylog"
	"github.com/bendrucker/sqlite-mcp/internal/rootowned"
	"github.com/bendrucker/sqlite-mcp/internal/sandbox"
	"github.com/bendrucker/sqlite-mcp/internal/tools"
	"github.com/bendrucker/sqlite-mcp/internal/xpc"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sqlite-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath, allowSameUser := lockedConfig, false
	if !locked {
		flag.StringVar(&configPath, "config", "~/.config/sqlite-mcp/config.toml", "configuration file")
		flag.BoolVar(&allowSameUser, "allow-same-user", false, "on macOS, allow a caller without a requirement, which accepts any process running as this user (unsafe once the server holds privacy grants)")
	}
	flag.Usage = usage
	flag.Parse()

	if flag.Arg(0) == "check-pack" && !locked {
		return checkPack(flag.Args()[1:])
	}

	cfgPath, err := filepath.Abs(config.ExpandHome(configPath))
	if err != nil {
		return err
	}
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	if err := sandbox.SetHeapLimit(cfg.HeapLimit); err != nil {
		return err
	}
	if flag.Arg(0) == "install-agent" {
		return installAgent(cfg, agentArgs(cfgPath, allowSameUser))
	}
	cat := catalog.New(cfg.Databases)
	defer cat.Close()

	switch cmd := flag.Arg(0); cmd {
	case "check":
		return check(cat)
	case "", "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serve(ctx, cfg, cat, allowSameUser)
	default:
		flag.Usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

// lockedConfig is the only config a locked build reads.
const lockedConfig = "/Library/Application Support/sqlite-mcp/config.toml"

func usage() {
	out := flag.CommandLine.Output()
	if locked {
		fmt.Fprint(out, "usage: sqlite-mcp [serve|check|install-agent]\n\n")
	} else {
		fmt.Fprint(out, "usage: sqlite-mcp [flags] [serve|check|install-agent]\n       sqlite-mcp check-pack [-db path] dir\n\n")
	}
	fmt.Fprint(out, "  serve          serve XPC and the socket launchd passes, or the configured socket (default)\n"+
		"  check          snapshot every database, print their status and exit\n"+
		"  install-agent  run this binary with this config as a launchd agent; does nothing\n"+
		"                 when that agent is already loaded\n")
	if locked {
		fmt.Fprintf(out, "\nThe config is %s. Only root may change it, or the notes and packs it names.\n", lockedConfig)
		return
	}
	fmt.Fprint(out, "  check-pack     apply the view pack in dir to its testdata fixture, or to the\n"+
		"                 database at -db, and check that requires covers every read\n\n")
	flag.PrintDefaults()
}

func loadConfig(path string) (*config.Config, error) {
	if !locked {
		cfg, err := config.Load(path)
		if err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
		return cfg, nil
	}
	cfg, err := config.LoadChecked(path, rootowned.Check)
	if err != nil {
		return nil, fmt.Errorf("config: %w\nPut yours in place with:\n  sudo mkdir -p %q\n  sudo install -m 644 config.toml %q\nand copy the notes and packs it names there with sudo too", err, filepath.Dir(path), path)
	}
	return cfg, nil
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

// serve answers on the socket until ctx is done.
func serve(ctx context.Context, cfg *config.Config, cat *catalog.Catalog, allowSameUser bool) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	check, checkMessage, err := peerCheck(cfg.Callers, allowSameUser)
	if err != nil {
		return err
	}

	qlog, err := openLog(cfg.QueryLog)
	if err != nil {
		return fmt.Errorf("query log: %w", err)
	}
	defer qlog.Close()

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
		Scopes:   cfg.Scopes(),
	}).Register(server)

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:             true,
		JSONResponse:          true,
		MaxRequestBodyBytes:   1 << 20,
		CrossOriginProtection: http.NewCrossOriginProtection(),
		Logger:                logger,
	})

	onReject := func(err error) { logger.Warn("rejected connection", "error", err) }
	var ln *peercheck.Listener
	activated := false
	if cfg.Socket != "" {
		if ln, activated, err = listen(cfg.Socket, check, onReject); err != nil {
			return fmt.Errorf("listen: %w", err)
		}
		ln.RejectReply = []byte(forbidden)
	}
	// launchd registers the Mach service, so only its agent can serve XPC.
	var xln *xpc.Listener
	if activated || ln == nil {
		if xln, err = xpc.Listen(label, checkMessage, onReject); err != nil {
			return fmt.Errorf("listen: %w", err)
		}
	}

	srv := &http.Server{
		Handler:           withPeer(handler, logger),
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
	logger.Info("listening", "socket", cfg.Socket, "launchd", activated, "xpc", xln != nil, "callers", callers, "version", version())
	stopped := make(chan error, 2)
	if ln != nil {
		go func() { stopped <- srv.Serve(ln) }()
	}
	if xln != nil {
		go func() {
			err := srv.Serve(xln)
			if ln != nil && !errors.Is(err, http.ErrServerClosed) {
				// An agent installed by an older version has only the socket.
				logger.Warn("not serving XPC; run install-agent", "error", err)
				return
			}
			stopped <- err
		}()
	}
	if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// listen takes the socket launchd opened for the agent, or opens the
// configured one when the server wasn't started that way. Closing the
// listener removes a socket it opened and leaves launchd's in place.
func listen(path string, check peercheck.Check, onReject func(error)) (ln *peercheck.Listener, activated bool, err error) {
	ul, err := launchd.Listener()
	switch {
	case err == nil:
		ln, err = peercheck.Adopt(path, ul, check, onReject)
		if err != nil {
			ul.Close()
		}
		return ln, true, err
	case errors.Is(err, launchd.ErrNotActivated):
		ln, err = peercheck.Listen(path, check, onReject)
		return ln, false, err
	default:
		return nil, false, err
	}
}

// label names the launchd agent and the Mach service it registers. It is a
// variable so that a test can build a server beside an installed one.
var label = "com.bendrucker.sqlite-mcp"

// agentArgs are the arguments that start this binary with this config.
func agentArgs(cfgPath string, allowSameUser bool) []string {
	if locked {
		return []string{"serve"}
	}
	args := []string{"-config", cfgPath}
	if allowSameUser {
		args = append(args, "-allow-same-user")
	}
	return append(args, "serve")
}

// installAgent loads the agent that runs this binary with args.
func installAgent(cfg *config.Config, args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// A package manager's link to the binary may move to another version.
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	agent := newAgent(exe, home, cfg.Socket, args)
	changed, err := agent.Install(
		filepath.Join(home, "Library", "LaunchAgents", label+".plist"),
		func() error {
			if cfg.Socket == "" {
				return nil
			}
			return prepareSocket(cfg.Socket)
		},
	)
	if err != nil {
		return err
	}
	if changed {
		fmt.Printf("%s now runs %s\nLogs: %s\n", label, exe, agent.Log)
	}
	return nil
}

func newAgent(exe, home, socket string, args []string) launchd.Agent {
	return launchd.Agent{
		Label:   label,
		Program: exe,
		Args:    args,
		Socket:  socket,
		Log:     filepath.Join(home, "Library", "Logs", "sqlite-mcp.log"),

		MachService: label,
	}
}

// prepareSocket readies path for launchd, which creates the socket but not its
// directory, and won't bind over a socket an earlier listener left.
func prepareSocket(path string) error {
	if err := peercheck.PrepareDir(filepath.Dir(path)); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		return os.Remove(path)
	}
	return nil
}

// forbidden answers a rejected peer, so its client can tell a refusal from a
// crash. It doesn't say which identity the server saw; the log does.
var forbidden = func() string {
	body := "this peer is not allowed\n"
	return fmt.Sprintf("HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}()

// peerCheck returns the checks for socket and XPC clients. Both match a process
// to the first caller whose requirement it satisfies. On macOS any process
// running as this user could otherwise use the server's privacy grants, so a
// caller without a requirement needs -allow-same-user.
func peerCheck(callers []config.Caller, allowSameUser bool) (peercheck.Check, xpc.Check, error) {
	conns := make([]peercheck.Rule[*net.UnixConn], 0, len(callers))
	messages := make([]peercheck.Rule[peercheck.Message], 0, len(callers))
	add := func(name string, conn peercheck.Check, message xpc.Check) {
		conns = append(conns, peercheck.Rule[*net.UnixConn]{Name: name, Check: conn})
		messages = append(messages, peercheck.Rule[peercheck.Message]{Name: name, Check: message})
	}
	for _, c := range callers {
		if c.Requirement == "" {
			if runtime.GOOS == "darwin" && !allowSameUser {
				err := fmt.Errorf("caller %q has no requirement; on macOS set it to the code requirement of the client that connects (such as Tailgate's)", c.Name)
				if !locked {
					err = fmt.Errorf("%w, or pass -allow-same-user to accept any process running as you", err)
				}
				return nil, nil, err
			}
			add(c.Name, peercheck.SameUser, peercheck.SameUserMessage)
			continue
		}
		req, err := peercheck.CodeRequirement(c.Requirement)
		if err != nil {
			return nil, nil, fmt.Errorf("caller %q: %w", c.Name, err)
		}
		add(c.Name, req.CheckConn, req.CheckMessage)
	}
	return peercheck.FirstMatch(conns...), peercheck.FirstMatch(messages...), nil
}

// withPeer passes the verified peer to tool handlers as a header, replacing
// anything the client sent under that name. It refuses a request whose peer no
// longer passes the check the connection was accepted on.
func withPeer(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(tools.PeerHeader)
		r.Header.Del(tools.CallerHeader)
		p, err := peercheck.FromContext(r.Context())
		if err != nil {
			logger.Warn("rejected request", "error", err)
			w.Header().Set("Connection", "close")
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r.Header.Set(tools.PeerHeader, p.String())
		r.Header.Set(tools.CallerHeader, p.Caller)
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
