package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/yashraghav25/beam/internal/config"
)

// tokenCmd implements "beam token [show|rotate]".
//
// The token is printed ONLY here, never in logs or the startup banner. It goes to stdout ALONE
// (notes go to stderr), so `$t = .\beam.exe token rotate` captures exactly the token.
func tokenCmd(sub, cfgPath string, stdout, stderr io.Writer) error {
	switch sub {
	case "", "show":
		cfg, _, err := config.LoadOrCreate(cfgPath)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, cfg.Token)
		return nil

	case "rotate":
		return rotateToken(cfgPath, stdout, stderr)

	default:
		return fmt.Errorf("unknown token command %q (want: show, rotate)", sub)
	}
}

// rotateToken replaces the token in the config file.
//
// Why rotate at all: the token is the ONLY thing protecting the clipboard and download folder
// from everyone else on your Wi-Fi. If it leaks (you pasted it into a chat, a screenshot, a
// shared laptop), rotation makes the leaked copy worthless.
func rotateToken(cfgPath string, stdout, stderr io.Writer) error {
	// Re-read the file instead of reusing the cfg that run() loaded: run() may have applied a
	// command-line override (-port 9000), and saving THAT would silently make the override
	// permanent. Change exactly one field, the token, and nothing else.
	cfg, _, err := config.LoadOrCreate(cfgPath)
	if err != nil {
		return err
	}
	tok, err := config.NewToken()
	if err != nil {
		return err
	}
	cfg.Token = tok
	if err := config.Save(cfgPath, cfg); err != nil { // atomic: temp file + fsync + rename
		return err
	}

	fmt.Fprintln(stdout, tok)
	fmt.Fprintln(stderr, "New token saved. The old token stops working when beam (re)starts.")
	fmt.Fprintln(stderr, "Update it in every phone shortcut: Beam text, Beam secret, Beam file.")

	// beam reads the token once at startup, so a RUNNING beam still accepts the old one. Tell the
	// user instead of letting them believe the old token is already dead.
	switch whoIsOnPort(cfg.Port) {
	case portBeam:
		fmt.Fprintf(stderr, "beam is running on port %d. Restart it now: until then, the OLD token is still accepted.\n", cfg.Port)
	case portOther:
		fmt.Fprintf(stderr, "Note: another program is using port %d, so beam won't be able to start there.\n", cfg.Port)
	}
	return nil
}

type portState int

const (
	portFree  portState = iota // nothing answers
	portBeam                   // a beam answered /v0/ping
	portOther                  // something answers, but it isn't beam
)

// whoIsOnPort ASKS instead of inferring.
//
// The first version tried to bind the port and treated "bind failed" as "beam is running". That
// broke on Windows: Windows lets a bind to all addresses (":53318") succeed while another socket
// holds one specific address ("127.0.0.1:53318"), and Linux doesn't. Bind semantics differ by OS;
// "does something answer /v0/ping like beam?" means the same thing everywhere.
//
// v1.1: beam normally speaks HTTPS, so try that first, then plain HTTP (-insecure-http).
func whoIsOnPort(port int) portState {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for _, scheme := range []string{"https", "http"} {
		if isBeam, answered := pingBeam(scheme + "://" + addr + "/v0/ping"); answered {
			if isBeam {
				return portBeam
			}
			return portOther
		}
	}
	// No HTTP(S) answer at all. Is anything listening (some non-HTTP program)?
	if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
		c.Close()
		return portOther
	}
	return portFree
}

// pingBeam GETs url. answered: a real HTTP response came back. isBeam: it was beam's /v0/ping.
func pingBeam(url string) (isBeam, answered bool) {
	client := &http.Client{
		Timeout: 700 * time.Millisecond,
		Transport: &http.Transport{
			Proxy: nil, // never send a localhost probe through a proxy
			// Detection only: we send nothing secret and only decide which message to print, so
			// skipping certificate checks here is safe. (Real clients PIN; see tlscert.)
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	resp, err := client.Get(url)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	var ping struct {
		API string `json:"api"`
	}
	ok := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&ping) == nil && ping.API == "v0"
	return ok, true
}
