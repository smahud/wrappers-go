// Parity: nvidia-python/src/main.py:5390-5430; nous/src/main.py:3105-3180; openrouter/src/main.py:755-822; common/middleware.py:111-125 | DEPLOY-026, DEPLOY-031, DEPLOY-032, CONTRACT-036, CONTRACT-038, HOT-003, HOT-004, HOT-031, HOT-032, LOG-001, LOG-002, LOG-003
package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/smahud/wrappers-go/internal/envfile"
	"github.com/smahud/wrappers-go/internal/logx"
)

// Defaults of the process lifecycle.
const (
	DefaultDrainSec    = 30
	DefaultDrainGrace  = 5 * time.Second
	supervisorStopWait = 10 * time.Second
	defaultReadHeader  = 30 * time.Second
	defaultIdle        = 75 * time.Second
)

// RunOptions makes Run testable; Run itself uses the process defaults.
type RunOptions struct {
	// Args are the command-line arguments without the program name (--host, --port).
	Args []string
	// Environ is the OS environment ("NAME=value"); nil reads the process environment.
	Environ []string
	Stdout  io.Writer
	Stderr  io.Writer
	// Stop is the shutdown trigger: cancelling it behaves like SIGTERM. Nil never triggers.
	Stop context.Context
	// Signals installs the SIGINT/SIGTERM handlers (the real process).
	Signals bool
	// Store receives the boot/reloaded environment (default envfile.Default(), behind envfile.Current()).
	Store *envfile.Store
	// OnListen is called with the bound address once the listener is up and before serving.
	OnListen func(net.Addr)
}

// Run is the only entry point of every main: os.Exit(app.Run(spec)). It owns boot, validation, the
// server and the graceful shutdown, and returns the exit code (0 after a clean shutdown, 1 for a
// startup or serve failure, 2 for bad flags).
func Run(spec Spec) int {
	return RunWith(spec, RunOptions{
		Args:    os.Args[1:],
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
		Signals: true,
	})
}

// RunWith is Run with explicit inputs. Sequence (design section 3.5): flags -> boot env (OS wins,
// WRAPPER_SKIP_DOTENV exactly "true", HOT-003/HOT-004) -> logging -> validation (DEPLOY-031) -> Build ->
// env service Start after the pool exists (HOT-032) -> supervised tasks -> listen/serve; on SIGTERM or
// SIGINT: stop the env watcher first (HOT-031), Shutdown bounded by the drain window, on timeout cancel
// the base context, wait the request tracker, join the supervisor, OnStop in reverse order.
func RunWith(spec Spec, opts RunOptions) int {
	out, errOut := opts.Stdout, opts.Stderr
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}
	SetBuildName(spec.Name)

	// 1. flags: authoritative over LISTEN_* (systemd passes --host/--port).
	fs := flag.NewFlagSet(spec.Name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	flagHost := fs.String("host", "", "bind host (overrides the environment)")
	flagPort := fs.Int("port", 0, "bind port (overrides the environment)")
	if err := fs.Parse(opts.Args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	hostSet, portSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "host":
			hostSet = true
		case "port":
			portSet = true
		}
	})

	// 2. boot environment: the OS wins over the file (setdefault); never mutates the process environment.
	environ := opts.Environ
	if environ == nil {
		environ = envfile.ProcessEnviron()
	}
	store := opts.Store
	if store == nil {
		store = envfile.Default()
	}
	bootSpec := spec.Boot
	if len(bootSpec.Defaults) == 0 && spec.EnvFile != "" {
		bootSpec.Defaults = []string{absPath(spec.EnvFile)}
	}
	boot := envfile.Boot(environ, bootSpec)
	store.Publish(boot.View)
	env := boot.View

	// 3. logging (never fatal).
	logs := setupLogs(spec, env, out)
	defer logs.Close()
	log := logs.Logger(spec.Log.Name)
	for _, p := range boot.Problems {
		log.Warnf("[env] boot dotenv skipped: %v", p)
	}
	if root := logs; root.FileErr() != nil {
		log.Warnf("[logging] log file unavailable (%v); logging to stdout only", root.FileErr())
	}

	// 4. validation: per-wrapper validate_config, then the import-time numeric variables.
	if spec.Validate != nil {
		if err := spec.Validate(env, out); err != nil {
			return 1
		}
	}
	portVar := spec.PortEnv
	if portVar == "" {
		portVar = "LISTEN_PORT"
	}
	hostVar := spec.HostEnv
	if hostVar == "" {
		hostVar = "LISTEN_HOST"
	}
	ints := append([]string{portVar}, spec.IntVars...)
	err := envfile.ValidateNumbers(env, ints, spec.FloatVars)
	if err == nil {
		err = envfile.ValidateIntChains(env, spec.IntChains)
	}
	if err != nil {
		fmt.Fprintf(out, "❌ ERROR: %s\n", err)
		log.Errorf("[startup] invalid numeric configuration: %v", err)
		return 1
	}

	// 5. bind address: flag > env > default (AUTH-042, DEPLOY-032).
	host := spec.DefaultHost
	if v, ok := env.Lookup(hostVar); ok {
		host = v
	}
	port64, _ := env.Int(portVar, int64(spec.DefaultPort))
	port := int(port64)
	if hostSet {
		host = *flagHost
	}
	if portSet {
		port = *flagPort
	}

	// 6. build the service.
	baseCtx, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	rt := &Runtime{
		Spec: spec, Ctx: baseCtx, Env: store, Logs: logs, Log: log, Host: host, Port: port, Out: out,
		Tasks:  NewSupervisor(context.Background(), log),
		reload: envfile.NewCallbackSet(logs.Logger("wrapper.env")),
	}
	if m := spec.Messages.Start; m != "" {
		log.Infof(m, spec.Version, Build().GitCommit)
	}
	var onStopDone bool
	runOnStop := func() {
		if onStopDone {
			return
		}
		onStopDone = true
		ctx, cancel := context.WithTimeout(context.Background(), supervisorStopWait)
		defer cancel()
		for i := len(spec.OnStop) - 1; i >= 0; i-- {
			safeCall(log, "OnStop", func() { spec.OnStop[i](ctx) })
		}
	}
	if spec.Build == nil {
		log.Errorf("[startup] no Build function")
		return 1
	}
	handler, tasks, err := spec.Build(baseCtx, rt)
	if err != nil {
		fmt.Fprintf(out, "❌ ERROR: %v\n", err)
		log.Errorf("[startup] build failed: %v", err)
		rt.Tasks.Stop(supervisorStopWait)
		runOnStop()
		return 1
	}

	// 7. env reload service: started AFTER the pool exists so a watcher sync can never race the
	// boot rebuild (HOT-032). The wrapper-level skip check does not strip (HOT-004).
	if !envfile.SkipDotenvWrapperLevel(env.Get(envfile.VarSkipDotenv)) {
		svc := envfile.NewService(envfile.Config{
			Path:  envfile.ResolvePath(env.Get, absPath(spec.EnvFile)),
			Apply: rt.reload.Apply,
			Store: store,
			Log:   logs.Logger("wrapper.env_reload"),
		})
		if !svc.Initialize() {
			log.Warnf("[env] boot snapshot unavailable; ownership baseline starts empty")
		}
		svc.Start()
		rt.service.Store(svc)
	}
	for _, t := range tasks {
		rt.Tasks.Go(t)
	}

	// 8. listen and serve.
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		fmt.Fprintf(out, "❌ ERROR: cannot bind %s:%d: %v\n", host, port, err)
		log.Errorf("[startup] cannot bind %s:%d: %v", host, port, err)
		rt.stopEnv()
		rt.Tasks.Stop(supervisorStopWait)
		runOnStop()
		return 1
	}
	addr := ln.Addr().(*net.TCPAddr)
	if m := spec.Messages.Ready; m != "" {
		log.Infof(m, host, addr.Port)
	}
	if opts.OnListen != nil {
		opts.OnListen(ln.Addr())
	}
	rh, idle := spec.ReadHeaderTimeout, spec.IdleTimeout
	if rh <= 0 {
		rh = defaultReadHeader
	}
	if idle <= 0 {
		idle = defaultIdle
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: rh,
		IdleTimeout:       idle,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ErrorLog:          stdlog.New(logWriter{logs.Logger("wrapper.http")}, "", 0),
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	var serveErr atomic.Value
	var serveWG sync.WaitGroup
	serveWG.Add(1)
	go func() {
		defer serveWG.Done()
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			serveErr.Store(err)
		}
		runCancel()
	}()

	// 9. wait for the shutdown trigger (or a serve failure).
	stop := opts.Stop
	if stop == nil {
		stop = context.Background()
	}
	var stopSignals context.CancelFunc = func() {}
	if opts.Signals {
		stop, stopSignals = signal.NotifyContext(stop, syscall.SIGINT, syscall.SIGTERM)
	}
	select {
	case <-stop.Done():
	case <-runCtx.Done():
	}
	// A second signal during the drain terminates immediately (default action), like a forced exit.
	stopSignals()

	code := 0
	if e, ok := serveErr.Load().(error); ok && e != nil {
		log.Errorf("[server] serve failed: %v", e)
		code = 1
	}
	rt.shutdown(srv, store, &serveWG, baseCancel, runOnStop)
	runCancel()
	return code
}

func (rt *Runtime) stopEnv() {
	if s := rt.service.Load(); s != nil {
		s.Stop()
	}
}

// shutdown is the ordered graceful shutdown (design D10, HOT-031, CONTRACT-036).
func (rt *Runtime) shutdown(srv *http.Server, store *envfile.Store, serveWG *sync.WaitGroup, baseCancel context.CancelFunc, onStop func()) {
	spec, log := rt.Spec, rt.Log
	if m := spec.Messages.Stopping; m != "" {
		log.Infof("%s", m)
	}
	// (1) the env watcher stops first so no reload races teardown.
	rt.stopEnv()

	// (2) Shutdown bounded by the drain window; in-progress streams complete.
	window, skip := drainWindow(spec, store.Load(), log)
	ctx, cancel := context.WithTimeout(context.Background(), window)
	if skip {
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), 0)
	}
	err := srv.Shutdown(ctx)
	cancel()
	if err == nil {
		if m := spec.Messages.Drained; m != "" {
			log.Infof("%s", m)
		}
	} else {
		remaining := 0
		if spec.InFlight != nil {
			remaining = spec.InFlight()
		}
		if m := spec.Messages.DrainTimeout; m != "" {
			log.Warnf(m, remaining)
		}
		// (3) drain window expired: cancel the base context so remaining streams abort and release.
		baseCancel()
	}
	if spec.Drain != nil {
		grace := spec.DrainGrace
		if grace <= 0 {
			grace = DefaultDrainGrace
		}
		gctx, gcancel := context.WithTimeout(context.Background(), grace)
		safeCall(log, "Drain", func() {
			if derr := spec.Drain(gctx); derr != nil {
				log.Warnf("[lifecycle] request tracker did not drain: %v", derr)
			}
		})
		gcancel()
	}
	_ = srv.Close() // force-close whatever is still connected
	serveWG.Wait()

	// (4) cancel and join the supervised tasks, then (5) OnStop in reverse order.
	rt.Tasks.Stop(supervisorStopWait)
	onStop()
	baseCancel()
	if m := spec.Messages.Complete; m != "" {
		log.Infof("%s", m)
	}
}

// drainWindow returns the drain duration. Nous hard-codes 30 s; the others read SHUTDOWN_DRAIN_SEC
// (default 30). A malformed value skips the drain entirely, like nvidia's "drain skipped" path.
func drainWindow(spec Spec, env *envfile.View, log *logx.Logger) (time.Duration, bool) {
	if spec.DrainSec > 0 {
		return time.Duration(spec.DrainSec) * time.Second, false
	}
	n, err := env.Int("SHUTDOWN_DRAIN_SEC", DefaultDrainSec)
	if err != nil {
		log.Warnf("[lifecycle] drain skipped: %v", err)
		return 0, true
	}
	if n <= 0 {
		return 0, true
	}
	return time.Duration(n) * time.Second, false
}

func safeCall(log *logx.Logger, what string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Errorf("[lifecycle] %s panicked: %v", what, r)
		}
	}()
	fn()
}

func absPath(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// setupLogs builds the root logger from the boot environment (LOG-001..003): LOG_FILE (default per
// service), WRAPPER_JSON_LOG (lower-case in 1/true/yes), rotation (LOG_MAX_BYTES default 50 MiB,
// LOG_BACKUP_COUNT default 3) for the rotating wrappers. Invalid LOG_* numbers fall back to the defaults
// so logging itself never prevents startup (the numeric check of the service variables is separate).
func setupLogs(spec Spec, env *envfile.View, out io.Writer) *logx.Root {
	cfg := logx.Config{
		Label:        spec.Log.Label,
		JSON:         logx.JSONEnabled(env.Get("WRAPPER_JSON_LOG")),
		FallbackFile: spec.Log.FallbackFile,
		Rotate:       spec.Log.Rotate,
		MaxBytes:     logx.DefaultMaxBytes,
		BackupCount:  logx.DefaultBackupCount,
		Stdout:       out,
	}
	file := spec.Log.DefaultFile
	if v, ok := env.Lookup("LOG_FILE"); ok {
		file = v
	}
	cfg.File = file
	if spec.Log.Rotate {
		if n, err := env.Int("LOG_MAX_BYTES", logx.DefaultMaxBytes); err == nil {
			cfg.MaxBytes = n
		}
		if n, err := env.Int("LOG_BACKUP_COUNT", logx.DefaultBackupCount); err == nil {
			cfg.BackupCount = int(n)
		}
	}
	return logx.Setup(cfg)
}

// logWriter adapts the net/http server error log to a logx logger.
type logWriter struct{ l *logx.Logger }

func (w logWriter) Write(p []byte) (int, error) {
	n := len(p)
	for n > 0 && (p[n-1] == '\n' || p[n-1] == '\r') {
		n--
	}
	w.l.Warnf("%s", string(p[:n]))
	return len(p), nil
}
