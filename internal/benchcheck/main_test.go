package main

import (
	"strings"
	"testing"
)

const sampleOutput = `goos: linux
goarch: amd64
pkg: github.com/Romario-Francisco-Soares/GoFastApi
cpu: Intel(R) Core(TM) i5
BenchmarkServeStatic-12              1000000               579.3 ns/op             296 B/op          5 allocs/op
BenchmarkServeStatic-12              1000000               580.1 ns/op             300 B/op          5 allocs/op
BenchmarkServeDynamic-8              500000               712.1 ns/op             328 B/op          6 allocs/op
BenchmarkServeJSONBody-8             300000              4269.0 ns/op            1657 B/op         26 allocs/op
PASS
ok  	github.com/Romario-Francisco-Soares/GoFastApi	2.345s
`

func TestParseExtractsBenchmarks(t *testing.T) {
	samples, err := parse(strings.NewReader(sampleOutput))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(samples) != 3 {
		t.Fatalf("benchmarks=%d, esperado 3", len(samples))
	}

	static, ok := samples["BenchmarkServeStatic"]
	if !ok {
		t.Fatal("BenchmarkServeStatic ausente")
	}
	if len(static.bytes) != 2 || len(static.allocs) != 2 {
		t.Fatalf("amostras=%d/%d, esperado 2/2", len(static.bytes), len(static.allocs))
	}
	if got := median(static.bytes); got != 300 {
		t.Fatalf("mediana B/op=%d, esperado 300", got)
	}
	if got := median(static.allocs); got != 5 {
		t.Fatalf("mediana allocs/op=%d, esperado 5", got)
	}
}

func TestCompareFailsOnAllocationRegression(t *testing.T) {
	base := &baseline{Benchmarks: map[string]metric{
		"BenchmarkServeStatic": {BytesPerOp: 296, AllocsPerOp: 5},
	}}

	ok := map[string]metric{
		"BenchmarkServeStatic": {BytesPerOp: 300, AllocsPerOp: 5},
	}
	if err := compare(base, ok, 0.10); err != nil {
		t.Fatalf("variação dentro da tolerância não deveria falhar: %v", err)
	}

	regressed := map[string]metric{
		"BenchmarkServeStatic": {BytesPerOp: 300, AllocsPerOp: 6},
	}
	if err := compare(base, regressed, 0.10); err == nil {
		t.Fatal("aumento de allocs/op deveria falhar")
	}

	bytesRegressed := map[string]metric{
		"BenchmarkServeStatic": {BytesPerOp: 400, AllocsPerOp: 5},
	}
	if err := compare(base, bytesRegressed, 0.10); err == nil {
		t.Fatal("aumento de B/op acima da tolerância deveria falhar")
	}

	if err := compare(base, map[string]metric{}, 0.10); err == nil {
		t.Fatal("benchmark ausente deveria falhar")
	}
}

func TestWriteBaselineRoundTrip(t *testing.T) {
	path := t.TempDir() + "/baseline.json"
	current := map[string]metric{
		"BenchmarkServeStatic": {BytesPerOp: 296, AllocsPerOp: 5},
	}
	previous := goVersion
	goVersion = func() string { return "go1.26.11" }
	t.Cleanup(func() { goVersion = previous })

	if err := writeBaseline(path, current); err != nil {
		t.Fatalf("writeBaseline: %v", err)
	}
	base, err := readBaseline(path)
	if err != nil {
		t.Fatalf("readBaseline: %v", err)
	}
	if base.GoVersion != "1.26.11" {
		t.Fatalf("go_version=%q", base.GoVersion)
	}
	if base.Benchmarks["BenchmarkServeStatic"].AllocsPerOp != 5 {
		t.Fatalf("baseline não preservou allocs: %+v", base.Benchmarks)
	}
}
