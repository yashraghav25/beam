// Package stats reads beam's JSON log (-log-file) and checks the measured numbers against the
// milestone exit criteria in docs/DESIGN.md. It turns "it seemed to work" into a verdict.
package stats

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
)

// Thresholds are the exit criteria. Defaults come from DESIGN.md §1 and docs/M0-RESULTS.md.
type Thresholds struct {
	MinShares    int     // M2: at least this many text shares in the session
	MaxP50Ms     float64 // M2: median phone->clipboard latency must be below this
	BaselineMbps float64 // M0's measured phone->laptop HTTP upload goodput
	TargetFrac   float64 // M4: large-file throughput must reach this fraction of the baseline
	MinFileBytes int64   // M4: only files at least this big count as "large"
}

func DefaultThresholds() Thresholds {
	return Thresholds{MinShares: 20, MaxP50Ms: 1000, BaselineMbps: 126.2, TargetFrac: 0.70, MinFileBytes: 400e6}
}

// FileEntry is one "file saved" log line.
type FileEntry struct {
	Name  string
	Bytes int64
	Ms    float64
	Mbps  float64
}

// Summary is everything extracted from one log.
type Summary struct {
	Lines        int                    // JSON log lines read
	Skipped      int                    // lines that weren't JSON (e.g. a text log passed by mistake)
	Status       map[string]map[int]int // path -> HTTP status -> count
	TextCopied   int
	Sensitive    int
	ClipboardMs  []float64 // laptop-side cost of each copy
	SincePhoneMs []float64 // phone timestamp -> clipboard done (only if the phone sent X-Beam-Sent-At)
	Files        []FileEntry
	AuthFailed   int
}

// line holds the fields beam logs; each log line uses some of them.
type line struct {
	Msg          string   `json:"msg"`
	Path         string   `json:"path"`
	Status       int      `json:"status"`
	Bytes        int64    `json:"bytes"`
	Sensitive    bool     `json:"sensitive"`
	ClipboardMs  float64  `json:"clipboard_ms"`
	SincePhoneMs *float64 `json:"since_phone_ms"` // pointer: absent and 0 are different things
	Name         string   `json:"name"`
	Ms           float64  `json:"ms"`
	Mbps         float64  `json:"mbps"`
}

// Parse reads JSON Lines from r. Non-JSON lines are counted and skipped, not fatal: a log that
// mixes in a stray panic message should still be summarized.
func Parse(r io.Reader) (*Summary, error) {
	s := &Summary{Status: map[string]map[int]int{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20) // allow long lines (long file names)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var l line
		if err := json.Unmarshal([]byte(raw), &l); err != nil {
			s.Skipped++
			continue
		}
		s.Lines++
		switch l.Msg {
		case "request":
			if s.Status[l.Path] == nil {
				s.Status[l.Path] = map[int]int{}
			}
			s.Status[l.Path][l.Status]++
		case "text copied":
			s.TextCopied++
			if l.Sensitive {
				s.Sensitive++
			}
			s.ClipboardMs = append(s.ClipboardMs, l.ClipboardMs)
			if l.SincePhoneMs != nil {
				s.SincePhoneMs = append(s.SincePhoneMs, *l.SincePhoneMs)
			}
		case "file saved":
			s.Files = append(s.Files, FileEntry{Name: l.Name, Bytes: l.Bytes, Ms: l.Ms, Mbps: l.Mbps})
		case "auth failed":
			s.AuthFailed++
		}
	}
	return s, sc.Err()
}

// Percentile uses the nearest-rank method: the smallest value with at least p of the data at or
// below it. For p50 of 20 values that's the 10th smallest. It never invents values between
// samples, which keeps small samples honest.
func Percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	rank := int(math.Ceil(p * float64(len(s))))
	return s[max(rank, 1)-1]
}

// Verdict is the outcome for one exit criterion.
type Verdict string

const (
	Pass        Verdict = "PASS"
	NotMet      Verdict = "NOT MET"
	NotMeasured Verdict = "NOT MEASURED"
)

// CheckM2: >= MinShares text shares, no share failed on beam's side, and (if the phone sent
// timestamps) median end-to-end latency below MaxP50Ms.
//
// "Failed on beam's side" means 5xx (including 503 clipboard busy): beam accepted the job and
// didn't deliver. 4xx is beam correctly REJECTING a request (wrong token, bad shortcut config),
// which is reported but isn't a delivery failure. The first rehearsal counted every >= 400 and
// failed M2 because of one deliberate wrong-token request: the metric measured the wrong thing.
func CheckM2(s *Summary, t Thresholds) (Verdict, []string) {
	var why, notes []string
	failed := 0
	codes := make([]int, 0, len(s.Status["/v0/text"]))
	for c := range s.Status["/v0/text"] {
		codes = append(codes, c)
	}
	sort.Ints(codes) // stable report order (map iteration order is random in Go)
	for _, status := range codes {
		n := s.Status["/v0/text"][status]
		switch {
		case status >= 500:
			failed += n
			why = append(why, fmt.Sprintf("%d share(s) failed on beam's side: HTTP %d", n, status))
		case status >= 400:
			notes = append(notes, fmt.Sprintf("note: %d request(s) rejected with HTTP %d (wrong token or shortcut config); not counted as delivery failures", n, status))
		}
	}
	if s.TextCopied == 0 {
		return NotMeasured, []string{"no text shares in this log"}
	}
	if s.TextCopied < t.MinShares {
		why = append(why, fmt.Sprintf("only %d shares; the criterion needs %d", s.TextCopied, t.MinShares))
	}
	if len(s.SincePhoneMs) == 0 {
		why = append(why, "end-to-end latency not measured: the phone didn't send X-Beam-Sent-At (see docs/M5-RESULTS.md)")
		if failed > 0 || s.TextCopied < t.MinShares {
			return NotMet, append(why, notes...)
		}
		return NotMeasured, append(why, notes...)
	}
	if p50 := Percentile(s.SincePhoneMs, 0.5); p50 >= t.MaxP50Ms {
		why = append(why, fmt.Sprintf("median phone->clipboard %.0f ms; the criterion is < %.0f ms", p50, t.MaxP50Ms))
	}
	if len(why) > 0 {
		return NotMet, append(why, notes...)
	}
	return Pass, notes
}

// CheckM4: at least one file >= MinFileBytes, and the median throughput of those large files
// reaches TargetFrac of the M0 baseline. Small files don't count: at a few MB, connection setup
// and TCP slow start dominate, so they measure latency, not throughput.
func CheckM4(s *Summary, t Thresholds) (Verdict, []string, float64) {
	var mbps []float64
	for _, f := range s.Files {
		if f.Bytes >= t.MinFileBytes {
			mbps = append(mbps, f.Mbps)
		}
	}
	target := t.BaselineMbps * t.TargetFrac
	if len(mbps) == 0 {
		return NotMeasured, []string{fmt.Sprintf("no upload of at least %d MB in this log; share a large video", t.MinFileBytes/1e6)}, math.NaN()
	}
	med := Percentile(mbps, 0.5)
	if med < target {
		return NotMet, []string{fmt.Sprintf("median %.1f Mbps over %d large file(s); target %.1f Mbps (%.0f%% of %.1f)", med, len(mbps), target, t.TargetFrac*100, t.BaselineMbps)}, med
	}
	return Pass, nil, med
}

// Write prints the human-readable report.
func (s *Summary) Write(w io.Writer, t Thresholds) {
	fmt.Fprintf(w, "beam stats: %d log lines", s.Lines)
	if s.Skipped > 0 {
		fmt.Fprintf(w, " (%d non-JSON lines skipped: was this written with -log-file?)", s.Skipped)
	}
	fmt.Fprintln(w)

	fmt.Fprintln(w, "\nRequests")
	paths := make([]string, 0, len(s.Status))
	for p := range s.Status {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		codes := make([]int, 0, len(s.Status[p]))
		for c := range s.Status[p] {
			codes = append(codes, c)
		}
		sort.Ints(codes)
		var parts []string
		for _, c := range codes {
			parts = append(parts, fmt.Sprintf("%d x%d", c, s.Status[p][c]))
		}
		fmt.Fprintf(w, "  %-10s %s\n", p, strings.Join(parts, ", "))
	}
	if s.AuthFailed > 0 {
		fmt.Fprintf(w, "  auth failures: %d\n", s.AuthFailed)
	}

	fmt.Fprintln(w, "\nText (M2)")
	fmt.Fprintf(w, "  copied: %d (sensitive: %d)\n", s.TextCopied, s.Sensitive)
	if len(s.ClipboardMs) > 0 {
		fmt.Fprintf(w, "  laptop-side clipboard ms: p50 %.2f  p95 %.2f  max %.2f\n",
			Percentile(s.ClipboardMs, 0.5), Percentile(s.ClipboardMs, 0.95), Percentile(s.ClipboardMs, 1))
	}
	if len(s.SincePhoneMs) > 0 {
		fmt.Fprintf(w, "  phone -> clipboard ms:     p50 %.0f  p95 %.0f  max %.0f  (n=%d; clock skew between phone and laptop adds error)\n",
			Percentile(s.SincePhoneMs, 0.5), Percentile(s.SincePhoneMs, 0.95), Percentile(s.SincePhoneMs, 1), len(s.SincePhoneMs))
	}
	v, why := CheckM2(s, t)
	printVerdict(w, "M2: >=20 shares, none fail on beam's side, median < 1 s", v, why)

	fmt.Fprintln(w, "\nFiles (M4)")
	for _, f := range s.Files {
		fmt.Fprintf(w, "  %8.1f MB  %7.1f Mbps  %s\n", float64(f.Bytes)/1e6, f.Mbps, f.Name)
	}
	if len(s.Files) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	v, why, _ = CheckM4(s, t)
	printVerdict(w, fmt.Sprintf("M4: large file >= %.0f Mbps (70%% of M0's %.1f)", t.BaselineMbps*t.TargetFrac, t.BaselineMbps), v, why)
}

func printVerdict(w io.Writer, name string, v Verdict, why []string) {
	fmt.Fprintf(w, "  => %s  %s\n", v, name)
	for _, r := range why {
		fmt.Fprintf(w, "     - %s\n", r)
	}
}

// Run implements "beam stats [flags] LOGFILE".
func Run(args []string, stdout, stderr io.Writer) error {
	t := DefaultThresholds()
	fs := flag.NewFlagSet("beam stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Float64Var(&t.BaselineMbps, "baseline-mbps", t.BaselineMbps, "M0 upload baseline (docs/M0-RESULTS.md)")
	fs.IntVar(&t.MinShares, "min-shares", t.MinShares, "M2: required number of text shares")
	minMB := fs.Int64("min-file-mb", t.MinFileBytes/1e6, "M4: smallest upload that counts as a large file, in MB")
	if err := fs.Parse(args); err != nil {
		return err
	}
	t.MinFileBytes = *minMB * 1e6
	if fs.NArg() != 1 {
		return errors.New("usage: beam stats [flags] LOGFILE")
	}
	f, err := os.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	defer f.Close()
	s, err := Parse(f)
	if err != nil {
		return fmt.Errorf("reading %s: %w", fs.Arg(0), err)
	}
	s.Write(stdout, t)
	return nil
}
