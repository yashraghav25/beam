// m0probe is a throwaway M0 diagnostic for beam. It is NOT part of beam itself.
//
// It answers two questions before any beam code exists:
//  1. Can the phone reach the laptop over this LAN at all? (firewall, client isolation)
//  2. How fast and how responsive is plain HTTP over this LAN, in each direction?
//
// It measures with HTTP rather than iperf3 on purpose: beam will move data over HTTP, so
// HTTP goodput (TCP + HTTP framing + browser stack) is the ceiling that actually matters.
//
// Build and run (on Windows, from the repo root):
//
//	go build -o m0probe.exe .\tools\m0probe\main.go
//	.\m0probe.exe
//
// Then open one of the printed URLs in the phone's browser.
// There is NO authentication: stop it (Ctrl+C) when you are done testing.
package main

import (
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	mib            = 1 << 20
	maxUploadBytes = 1 << 30 // 1 GiB: the probe never needs more; caps disk/memory abuse
	maxDownloadMiB = 1024
	maxReportBytes = 4 << 10
)

// chunk is 1 MiB of random bytes, generated once and reused for every download.
// Random (incompressible) so no layer in between can cheat by compressing it;
// reused so the server isn't measuring its own allocator.
var chunk = make([]byte, mib)

func main() {
	port := flag.Int("port", 53318, "TCP port (beam's default, one above LocalSend's 53317)")
	csvPath := flag.String("csv", "m0-results.csv", "file that every measurement is appended to")
	flag.Parse()

	if _, err := rand.Read(chunk); err != nil {
		log.Fatalf("generating random chunk: %v", err)
	}

	rec, err := newRecorder(*csvPath)
	if err != nil {
		log.Fatalf("opening %s: %v", *csvPath, err)
	}
	defer rec.close()

	mux := http.NewServeMux()
	// $ is used so that it matches exactly '/' and not all paths 
	mux.HandleFunc("GET /{$}", handleIndex(rec))
	mux.HandleFunc("GET /ping", handlePing)
	mux.HandleFunc("POST /upload", handleUpload(rec))
	mux.HandleFunc("GET /download", handleDownload)
	mux.HandleFunc("POST /report", handleReport(rec))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second, // http.ListenAndServe has no timeout by default - can tie up goroutine forever
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}

	// Listen explicitly (instead of ListenAndServe) so "port already in use" fails
	// loudly before we print URLs that would not work.
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		log.Fatalf("cannot listen on port %d: %v", *port, err)
	}

	fmt.Println("m0probe listening. Open one of these on your phone (same Wi-Fi):")
	for _, line := range lanCandidates(*port) {
		fmt.Println(line)
	}
	fmt.Printf("Results are appended to %s. Ctrl+C to stop.\n\n", *csvPath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	fmt.Println("stopped")
}

// ---------- handlers ----------

// phone sends get request to this handler - sends html+js in return
func handleIndex(rec *recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		// Reaching this handler from the phone IS the M0 reachability result.
		log.Printf("REACHED from %s (%s)", ip, r.UserAgent())
		rec.record("server", "reach", ip, 0, 0, r.UserAgent())

		host, _ := os.Hostname()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = page.Execute(w, map[string]string{"ClientIP": ip, "Host": host})
	}
}
//sends back tiny json when phone clicks /ping
func handlePing(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"t":%d}`, time.Now().UnixNano())
}
// upload from phone reaches this handler
func handleUpload(rec *recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := http.MaxBytesReader(w, r.Body, maxUploadBytes)
		start := time.Now()
		n, err := io.Copy(io.Discard, body) // measure the network, not the disk
		elapsed := time.Since(start)
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
				return
			}
			log.Printf("upload from %s aborted after %d bytes: %v", clientIP(r), n, err)
			http.Error(w, "upload aborted", http.StatusBadRequest)
			return
		}
		ms := float64(elapsed.Microseconds()) / 1000
		ip := clientIP(r)
		log.Printf("upload   %s  %7.1f MiB  %8.1f ms  %7.1f Mbps (server-measured)", ip, float64(n)/mib, ms, mbps(n, ms))
		rec.record("server", "upload", ip, n, ms, "")

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"bytes": n, "server_ms": ms})
	}
}
//download button handler
func handleDownload(w http.ResponseWriter, r *http.Request) {
	mb, err := strconv.Atoi(r.URL.Query().Get("mb"))
	if err != nil || mb < 1 || mb > maxDownloadMiB {
		http.Error(w, fmt.Sprintf("mb must be 1..%d", maxDownloadMiB), http.StatusBadRequest)
		return
	}
	// Content-Length lets the client compute progress and stops Go from using chunked encoding.
	w.Header().Set("Content-Length", strconv.Itoa(mb*mib))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	for i := 0; i < mb; i++ {
		if _, err := w.Write(chunk); err != nil {
			return // client went away
		}
	}
	// No server-side timing here on purpose: Write returning only means the bytes reached
	// the kernel send buffer, not the phone. The client's timing is the honest one.
}

type report struct {
	Kind     string  `json:"kind"`
	Bytes    int64   `json:"bytes"`
	ClientMs float64 `json:"client_ms"`
	P95Ms    float64 `json:"p95_ms"`
}
// report(json) is sent by phone when things are done on its side
func handleReport(rec *recorder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var rep report
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReportBytes)).Decode(&rep); err != nil {
			http.Error(w, "bad report", http.StatusBadRequest)
			return
		}
		ip := clientIP(r)
		switch rep.Kind {
		case "upload", "download":
			log.Printf("%-8s %s  %7.1f MiB  %8.1f ms  %7.1f Mbps (phone-measured)", rep.Kind, ip, float64(rep.Bytes)/mib, rep.ClientMs, mbps(rep.Bytes, rep.ClientMs))
			rec.record("client", rep.Kind, ip, rep.Bytes, rep.ClientMs, "")
		case "latency":
			log.Printf("latency  %s  p50 %.1f ms  p95 %.1f ms (phone-measured HTTP round trip)", ip, rep.ClientMs, rep.P95Ms)
			rec.record("client", "latency", ip, 0, rep.ClientMs, fmt.Sprintf("p95_ms=%.1f", rep.P95Ms))
		default:
			http.Error(w, "unknown kind", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---------- helpers ----------

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func mbps(bytes int64, ms float64) float64 {
	if ms <= 0 {
		return 0
	}
	return float64(bytes) * 8 / (ms / 1000) / 1e6
}

// lanCandidates lists every IPv4 address the phone could plausibly use, flagging adapters
// that are almost certainly wrong (WSL, Hyper-V, VPNs). Guessing one automatically is
// wrong often enough that showing all of them is the better UX.
func lanCandidates(port int) []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []string{"  (could not list interfaces: " + err.Error() + ")"}
	}
	var out []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() { // skip IPv6 and 169.254.x.x (no DHCP lease)
				continue
			}
			note := ""
			if looksVirtual(ifc.Name) {
				note = "   <- virtual adapter, probably not this one"
			}
			out = append(out, fmt.Sprintf("  http://%s:%d   [%s]%s", ip4, port, ifc.Name, note))
		}
	}
	if len(out) == 0 {
		out = append(out, "  (no IPv4 LAN address found: is Wi-Fi connected?)")
	}
	return out
}

func looksVirtual(name string) bool {
	n := strings.ToLower(name)
	for _, s := range []string{"vethernet", "wsl", "hyper-v", "virtualbox", "vmware", "vpn", "tailscale", "zerotier", "docker", "bluetooth"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// recorder appends one CSV row per measurement. Mutex because handlers run concurrently;
// Flush after every row so a Ctrl+C never loses data.
type recorder struct {
	mu sync.Mutex
	f  *os.File
	w  *csv.Writer
}

func newRecorder(path string) (*recorder, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	rec := &recorder{f: f, w: csv.NewWriter(f)}
	if st, err := f.Stat(); err == nil && st.Size() == 0 {
		rec.write([]string{"time", "measured_by", "kind", "client_ip", "bytes", "ms", "mbps", "extra"})
	}
	return rec, nil
}

func (r *recorder) record(by, kind, ip string, bytes int64, ms float64, extra string) {
	r.write([]string{
		time.Now().Format(time.RFC3339), by, kind, ip,
		strconv.FormatInt(bytes, 10),
		strconv.FormatFloat(ms, 'f', 1, 64),
		strconv.FormatFloat(mbps(bytes, ms), 'f', 1, 64),
		extra,
	})
}

func (r *recorder) write(row []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.w.Write(row); err != nil {
		log.Printf("csv write: %v", err)
		return
	}
	r.w.Flush()
}

func (r *recorder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.w.Flush()
	_ = r.f.Close()
}

// ---------- phone-side page ----------

var page = template.Must(template.New("index").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>beam M0 probe</title>
<style>
 body{font-family:system-ui,sans-serif;margin:16px;max-width:640px}
 .ok{background:#e6f4ea;border:1px solid #34a853;padding:10px;border-radius:8px}
 button{font-size:16px;padding:10px 14px;margin:4px 4px 4px 0;border-radius:8px}
 pre{background:#111;color:#eee;padding:10px;border-radius:8px;white-space:pre-wrap;min-height:120px}
</style></head><body>
<div class="ok"><b>Reached {{.Host}}.</b> The laptop sees this phone as <b>{{.ClientIP}}</b>.
 No firewall block and no client isolation on this path.</div>
<h3>Measure</h3>
<button onclick="run(fullRun)"><b>Full run</b> (about 1 min)</button><br>
<button onclick="run(()=>latency(30))">Latency x30</button>
<button onclick="run(()=>upload(50))">Upload 50 MiB</button>
<button onclick="run(()=>download(50))">Download 50 MiB</button>
<button onclick="run(()=>upload(200))">Upload 200 MiB</button>
<pre id="out"></pre>
<script>
const out = document.getElementById('out');
function log(s){ out.textContent += s + "\n"; }
function mbps(bytes, ms){ return (bytes*8/(ms/1000)/1e6).toFixed(1); }

// 1 MiB of random bytes, reused. getRandomValues is capped at 64 KiB per call.
let CHUNK = null;
function chunk(){
  if (!CHUNK){
    CHUNK = new Uint8Array(1<<20);
    for (let i = 0; i < CHUNK.length; i += 65536) crypto.getRandomValues(CHUNK.subarray(i, i+65536));
  }
  return CHUNK;
}
async function report(o){
  try { await fetch('/report', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(o)}); } catch(e) {}
}
async function latency(count){
  await fetch('/ping', {cache:'no-store'}); // warm up: the first request pays for the TCP handshake
  const xs = [];
  for (let i = 0; i < count; i++){
    const t0 = performance.now();
    await fetch('/ping?i='+i, {cache:'no-store'});
    xs.push(performance.now() - t0);
  }
  xs.sort((a,b)=>a-b);
  const q = p => xs[Math.min(xs.length-1, Math.floor(p*xs.length))];
  log('HTTP RTT  p50 '+q(.5).toFixed(1)+' ms   p95 '+q(.95).toFixed(1)+' ms   max '+xs[xs.length-1].toFixed(1)+' ms');
  await report({kind:'latency', bytes:0, client_ms:q(.5), p95_ms:q(.95)});
}
async function upload(mb){
  const blob = new Blob(new Array(mb).fill(chunk()), {type:'application/octet-stream'});
  const t0 = performance.now();
  const r = await fetch('/upload', {method:'POST', body:blob});
  if (!r.ok) throw new Error('upload HTTP '+r.status);
  const j = await r.json();
  const ms = performance.now() - t0;
  log('phone->laptop '+mb+' MiB: '+mbps(j.bytes, ms)+' Mbps (phone clock), '+mbps(j.bytes, j.server_ms)+' Mbps (laptop clock)');
  await report({kind:'upload', bytes:j.bytes, client_ms:ms});
}
async function download(mb){
  const t0 = performance.now();
  const r = await fetch('/download?mb='+mb, {cache:'no-store'});
  if (!r.ok) throw new Error('download HTTP '+r.status);
  const reader = r.body.getReader();
  let n = 0;
  for (;;){ const {done, value} = await reader.read(); if (done) break; n += value.length; }
  const ms = performance.now() - t0;
  log('laptop->phone '+mb+' MiB: '+mbps(n, ms)+' Mbps');
  await report({kind:'download', bytes:n, client_ms:ms});
}
async function fullRun(){
  await latency(30);
  for (let i = 0; i < 3; i++) await upload(50);   // 3 runs: you want the spread, not one lucky number
  for (let i = 0; i < 3; i++) await download(50);
  log('done. Numbers are also in m0-results.csv on the laptop.');
}
let busy = false;
async function run(fn){
  if (busy) return;
  busy = true;
  try { await fn(); } catch(e) { log('ERROR: '+e); } finally { busy = false; }
}
</script></body></html>`))
