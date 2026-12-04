// Command beam receives text and files from your phone over the LAN.
//
// Usage:
//
//	beam [flags] [serve]        run the server (default)
//	beam [flags] token [show]   print the bearer token to paste into the phone
//	beam [flags] token rotate   replace the token with a new one
//	beam [flags] fingerprint    print the TLS certificate fingerprint to pin in the phone
//	beam version                print the version (stamped in by tools/release)
//	beam install                install for this Windows user (Start menu, Settings > Apps, firewall)
//	beam uninstall [-purge]     remove it again
//	beam autostart on|off|status   opt-in "Start with Windows" (also in the tray menu)
//	beam firewall add|remove -port N   the inbound rule (install runs this elevated)
//
// On Windows, beam also shows a tray icon with notifications (disable with -no-tray).
//
//	beam stats [flags] LOGFILE  summarize a -log-file and check the milestone exit criteria
//
// Flags go BEFORE the command: beam -config my.json token
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"

	"github.com/yashraghav25/beam/internal/clipboard"
	"github.com/yashraghav25/beam/internal/config"
	"github.com/yashraghav25/beam/internal/install"
	"github.com/yashraghav25/beam/internal/netinfo"
	"github.com/yashraghav25/beam/internal/server"
	"github.com/yashraghav25/beam/internal/stats"
	"github.com/yashraghav25/beam/internal/store"
	"github.com/yashraghav25/beam/internal/tlscert"
	"github.com/yashraghav25/beam/internal/tray"
)

// version is overridden at release build time:
//
//	go build -ldflags "-X main.version=0.1.0" ./cmd/beam
var version = "0.1.0-dev"

func main() {
	// All real work happens in run, which returns an error. main is the only place that
	// decides the exit code, so deferred cleanups in run always execute (os.Exit skips defers).
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "beam:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("beam", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default: %AppData%\\beam\\config.json)")
	port := fs.Int("port", 0, "override the port from the config file")
	jsonLogs := fs.Bool("log-json", false, "log to the console as JSON instead of text")
	logFile := fs.String("log-file", "", "also append JSON logs to this file (for 'beam stats')")
	insecureHTTP := fs.Bool("insecure-http", false, "serve plain HTTP instead of HTTPS (only while migrating phone shortcuts)")
	noTray := fs.Bool("no-tray", false, "don't show the tray icon and notifications (Windows)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// stats only reads a log file. It must not load (or, on a fresh machine, CREATE) a config.
	if fs.Arg(0) == "stats" {
		return stats.Run(fs.Args()[1:], stdout, stderr)
	}
	if fs.Arg(0) == "version" {
		fmt.Fprintf(stdout, "beam %s (%s, %s/%s)\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return nil
	}

	path := *cfgPath
	if path == "" {
		var err error
		if path, err = config.DefaultPath(); err != nil {
			return err
		}
	}

	// These must work WITHOUT loading the config: uninstall even when the config is broken, and
	// firewall because it may run elevated as a different Windows account (see firewallCmd).
	switch fs.Arg(0) {
	case "uninstall":
		return uninstallCmd(fs.Args()[1:], path, stdout, stderr)
	case "firewall":
		return firewallCmd(fs.Args()[1:], stderr)
	case "autostart":
		return autostartCmd(fs.Args()[1:], stdout)
	}

	cfg, created, err := config.LoadOrCreate(path)
	if err != nil {
		return err
	}
	if *port != 0 {
		cfg.Port = *port // override for this run only; not saved
		if err := cfg.Validate(); err != nil {
			return err
		}
	}

	switch cmd := fs.Arg(0); cmd {
	case "", "serve":
		log, closeLog, err := newLogger(stderr, *jsonLogs, *logFile)
		if err != nil {
			return err
		}
		defer closeLog()
		return serve(serveOptions{cfg: cfg, cfgPath: path, created: created, insecureHTTP: *insecureHTTP, noTray: *noTray}, log, stdout)
	case "token":
		return tokenCmd(fs.Arg(1), path, stdout, stderr)
	case "install":
		return installCmd(fs.Args()[1:], cfg, stdout, stderr)
	case "fingerprint":
		id, created, err := tlscert.LoadOrCreate(tlsDir(path), cfg.Name)
		if err != nil {
			return err
		}
		if created {
			fmt.Fprintln(stderr, "Created a new TLS certificate:", id.CertPath)
		}
		fmt.Fprintln(stdout, id.Fingerprint) // alone on stdout, so it can be piped or captured
		return nil
	default:
		return fmt.Errorf("unknown command %q (want: serve, token, fingerprint, stats, version, install, uninstall, autostart, firewall)", cmd)
	}
}

// tlsDir keeps the certificate next to the config file (%AppData%\beam\tls), so -config
// gives tests (and a second profile) their own certificate too.
func tlsDir(cfgPath string) string {
	return filepath.Join(filepath.Dir(cfgPath), "tls")
}

type serveOptions struct {
	cfg          config.Config
	cfgPath      string
	created      bool // config was created on this run
	insecureHTTP bool
	noTray       bool
}

func serve(o serveOptions, log *slog.Logger, stdout io.Writer) error {
	cfg := o.cfg
	// Bind the port FIRST. Besides failing early with "port in use", holding the port proves no
	// other beam is running, which store.New relies on when it deletes leftover .part files.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.Port))
	if err != nil {
		return fmt.Errorf("listening on port %d: %w", cfg.Port, err)
	}
	defer ln.Close() // no-op once Serve owns it; closes it if we fail before serving

	dir, err := cfg.ResolvedDownloadDir()
	if err != nil {
		return err
	}
	files, err := store.New(dir)
	if err != nil {
		return err
	}

	clip, err := clipboard.NewSystem(log)
	switch {
	case errors.Is(err, clipboard.ErrUnsupported):
		// Lets you develop and run beam on Linux/WSL; text just goes to an in-memory fake.
		log.Warn("no system clipboard on this OS; received text is kept in memory only (dev mode)")
		clip = &clipboard.Fake{}
	case err != nil:
		return fmt.Errorf("starting clipboard: %w", err)
	}
	defer clip.Close()

	// HTTPS by default. The listener does the TLS handshake for every connection; handlers see
	// plain HTTP requests (with r.TLS set). Wrapping the listener (instead of ServeTLS) also means
	// HTTP/2 is never set up: see tlscert.ServerConfig for why beam stays on HTTP/1.1.
	scheme, fingerprint := "https", ""
	if o.insecureHTTP {
		scheme = "http"
		log.Warn("serving PLAIN HTTP (-insecure-http): tokens and text cross the network unencrypted. Use only while updating phone shortcuts.")
	} else {
		id, newCert, err := tlscert.LoadOrCreate(tlsDir(o.cfgPath), "beam "+cfg.Name)
		if err != nil {
			return err
		}
		if newCert {
			log.Info("created a new TLS certificate", "path", id.CertPath)
		}
		fingerprint = id.Fingerprint
		ln = tls.NewListener(ln, tlscert.ServerConfig(id))
	}

	// Shutdown is triggered by Ctrl+C OR by "Quit beam" in the tray menu. Both just cancel ctx.
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, quit := context.WithCancel(sigCtx)
	defer quit()

	// The tray is optional: without it (other OS, -no-tray, or a Win32 failure) beam still works.
	//
	// The typed-nil trap: if Start fails, tr is a nil *tray.Tray. Assigning THAT to an interface
	// gives a NON-nil interface holding a nil pointer, so the server's "nil means no notifier"
	// check would pass it through and crash on the first notice. Hence the explicit nil
	// interface variable, assigned only on success.
	var notifier server.Notifier
	if !o.noTray {
		copyFingerprint := func() error {
			if fingerprint == "" {
				return errors.New("beam is running without HTTPS")
			}
			c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			return clip.SetText(c, fingerprint, clipboard.Options{})
		}
		topt := tray.Options{
			Tooltip:           trayTooltip(scheme, cfg.Port),
			DownloadDir:       files.Dir(),
			OnCopyFingerprint: copyFingerprint,
			OnQuit:            quit,
		}
		// "Start with Windows" checkbox: OFF unless you turn it on. The registry is the single
		// source of truth (it's also what Task Manager > Startup apps shows), so the checkbox reads
		// it every time the menu opens instead of remembering a copy.
		if layout, err := install.DefaultLayout(os.Getenv); err == nil {
			if self, err := os.Executable(); err == nil {
				topt.AutostartEnabled = func() bool { on, _, _ := install.AutostartStatus(layout); return on }
				topt.OnToggleAutostart = func(enable bool) error { return install.SetAutostart(layout, enable, self) }
			}
		}
		tr, err := tray.Start(topt)
		switch {
		case errors.Is(err, tray.ErrUnsupported):
			// not Windows: nothing to say
		case err != nil:
			log.Warn("tray icon unavailable; continuing without it", "err", err)
		default:
			defer tr.Close() // runs after the server has shut down: the icon goes away last
			notifier = tr
		}
	}

	srv := server.New(server.Options{
		Name:      cfg.Name,
		Version:   version,
		Token:     cfg.Token,
		Logger:    log,
		Clipboard: clip,
		Files:     files,
		Notifier:  notifier,
	})
	httpSrv := server.NewHTTPServer(srv.Handler())
	// Route net/http's own messages (e.g. "TLS handshake error", "client sent an HTTP request to
	// an HTTPS server") into our logger, so they appear in -log-file and the console format.
	httpSrv.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)

	printBanner(stdout, cfg, o.cfgPath, o.created, files.Dir(), scheme, fingerprint)

	// Serve blocks, so it runs on its own goroutine. Its error comes back on a channel instead
	// of log.Fatal inside the goroutine (which would skip every deferred cleanup).
	// Buffered (size 1) so the goroutine can always send and exit, even if nobody receives.
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.Serve(ln) }()

	select {
	case err := <-errCh:
		return fmt.Errorf("server stopped: %w", err)
	case <-ctx.Done():
		log.Info("shutting down")
		stop() // a second Ctrl+C now kills the process immediately (default behaviour)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func printBanner(w io.Writer, cfg config.Config, cfgPath string, created bool, filesDir, scheme, fingerprint string) {
	fmt.Fprintf(w, "beam %s  (%s)\n", version, cfg.Name)
	fmt.Fprintf(w, "config: %s\n", cfgPath)
	fmt.Fprintf(w, "files:  %s\n", filesDir)
	if fingerprint != "" {
		// Public, not secret: it identifies the laptop. Safe to print, send, or photograph.
		fmt.Fprintf(w, "TLS fingerprint (pin this in every phone shortcut):\n  %s\n", fingerprint)
	} else {
		fmt.Fprintln(w, "WARNING: plain HTTP (-insecure-http). Not encrypted.")
	}
	if created {
		fmt.Fprintln(w, "first run: generated a new token. Show it with:  beam token")
	}
	fmt.Fprintln(w, "listening on:")
	cands, err := netinfo.Candidates()
	if err != nil {
		fmt.Fprintf(w, "  (could not list interfaces: %v)\n", err)
	}
	for _, c := range cands {
		note := ""
		if c.Virtual {
			note = "   <- virtual adapter, probably not this one"
		}
		fmt.Fprintf(w, "  %s://%s:%d   [%s]%s\n", scheme, c.IP, cfg.Port, c.Interface, note)
	}
	fmt.Fprintln(w, "Ctrl+C to stop.")
}

// trayTooltip shows the address the phone should use: the first non-virtual LAN address.
func trayTooltip(scheme string, port int) string {
	cands, _ := netinfo.Candidates()
	for _, c := range cands {
		if !c.Virtual {
			return fmt.Sprintf("beam: %s://%s:%d", scheme, c.IP, port)
		}
	}
	return "beam"
}
