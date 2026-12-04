package stats

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestPercentile_NearestRank(t *testing.T) {
	xs := []float64{50, 10, 40, 20, 30} // unsorted on purpose
	cases := map[float64]float64{0.5: 30, 0.95: 50, 1: 50, 0.2: 10, 0.01: 10}
	for p, want := range cases {
		if got := Percentile(xs, p); got != want {
			t.Errorf("p%.0f = %v, want %v", p*100, got, want)
		}
	}
	if !math.IsNaN(Percentile(nil, 0.5)) {
		t.Error("empty input should give NaN, not a made-up number")
	}
	if xs[0] != 50 {
		t.Error("Percentile must not reorder the caller's slice")
	}
}

// logOf builds a JSON-lines log like beam's -log-file output.
func logOf(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func textShare(clipMs, sinceMs float64, status int) []string {
	req := fmt.Sprintf(`{"msg":"request","method":"POST","path":"/v0/text","status":%d}`, status)
	if status != 204 {
		return []string{req}
	}
	copied := fmt.Sprintf(`{"msg":"text copied","bytes":42,"sensitive":false,"clipboard_ms":%v,"since_phone_ms":%v}`, clipMs, sinceMs)
	return []string{copied, req}
}

func TestM2_PassAndFailures(t *testing.T) {
	th := DefaultThresholds()

	var ok []string
	for i := 0; i < 20; i++ {
		ok = append(ok, textShare(3.5, 150+float64(i), 204)...)
	}
	s, _ := Parse(strings.NewReader(logOf(ok...)))
	if v, why := CheckM2(s, th); v != Pass {
		t.Fatalf("20 fast successful shares: %s %v", v, why)
	}

	withBusy := append(append([]string{}, ok...), textShare(0, 0, 503)...)
	s, _ = Parse(strings.NewReader(logOf(withBusy...)))
	if v, _ := CheckM2(s, th); v != NotMet {
		t.Fatalf("one 503 (beam failed to deliver) must fail the criterion, got %s", v)
	}

	// A rejected request (stranger with a wrong token) is reported, but doesn't fail delivery.
	withStranger := append(append([]string{}, ok...), textShare(0, 0, 401)...)
	s, _ = Parse(strings.NewReader(logOf(withStranger...)))
	v, why := CheckM2(s, th)
	if v != Pass || !strings.Contains(strings.Join(why, " "), "HTTP 401") {
		t.Fatalf("20 good shares + one 401: got %s %v; want PASS with a note about the 401", v, why)
	}

	s, _ = Parse(strings.NewReader(logOf(ok[:10]...))) // 5 shares (2 lines each)
	if v, _ := CheckM2(s, th); v != NotMet {
		t.Fatalf("5 shares must not pass, got %s", v)
	}
}

func TestM2_WithoutPhoneTimestampsIsNotMeasured(t *testing.T) {
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, `{"msg":"text copied","bytes":10,"clipboard_ms":3}`, `{"msg":"request","path":"/v0/text","status":204}`)
	}
	s, _ := Parse(strings.NewReader(logOf(lines...)))
	v, why := CheckM2(s, DefaultThresholds())
	if v != NotMeasured || !strings.Contains(strings.Join(why, " "), "X-Beam-Sent-At") {
		t.Fatalf("got %s %v; want NOT MEASURED explaining the missing timestamp", v, why)
	}
}

func TestM4(t *testing.T) {
	th := DefaultThresholds() // target 0.7 * 126.2 = 88.3 Mbps, large = 400 MB
	small := `{"msg":"file saved","name":"IMG.jpg","bytes":3574654,"ms":450,"mbps":63.5}`
	fast := `{"msg":"file saved","name":"trip.mp4","bytes":512000000,"ms":40000,"mbps":102.4}`
	slow := `{"msg":"file saved","name":"slow.mp4","bytes":512000000,"ms":80000,"mbps":51.2}`

	s, _ := Parse(strings.NewReader(logOf(small)))
	if v, _, _ := CheckM4(s, th); v != NotMeasured {
		t.Fatalf("only a small file: got %s, want NOT MEASURED (small files measure latency, not throughput)", v)
	}
	s, _ = Parse(strings.NewReader(logOf(small, fast)))
	if v, _, med := CheckM4(s, th); v != Pass || med != 102.4 {
		t.Fatalf("one fast large file: got %s (median %.1f)", v, med)
	}
	s, _ = Parse(strings.NewReader(logOf(slow)))
	if v, _, _ := CheckM4(s, th); v != NotMet {
		t.Fatalf("slow large file: got %s, want NOT MET", v)
	}
}

func TestParse_SkipsNonJSONAndCountsAuthFailures(t *testing.T) {
	in := logOf(
		`time=2026-12-04 level=INFO msg=request`, // a TEXT log line: wrong file passed
		`{"msg":"auth failed","remote":"192.168.29.66"}`,
		`{"msg":"request","path":"/v0/text","status":401}`,
		``,
	)
	s, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if s.Skipped != 1 || s.Lines != 2 || s.AuthFailed != 1 || s.Status["/v0/text"][401] != 1 {
		t.Fatalf("summary = %+v", s)
	}
}

func TestWrite_DoesNotPanicOnEmptyLog(t *testing.T) {
	s, _ := Parse(strings.NewReader(""))
	var b strings.Builder
	s.Write(&b, DefaultThresholds())
	if !strings.Contains(b.String(), "NOT MEASURED") {
		t.Fatalf("empty log report:\n%s", b.String())
	}
}
