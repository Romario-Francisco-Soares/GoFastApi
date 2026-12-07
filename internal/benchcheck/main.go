// Command benchcheck compara a saída de `go test -bench ... -benchmem` com um
// baseline versionado, falhando em regressões de alocação.
//
// Alocações (allocs/op) são determinísticas e comparadas de forma estrita;
// bytes por operação (B/op) usam uma tolerância percentual (padrão 10%) porque
// podem variar entre plataformas e versões do compilador. `ns/op` é ignorado de
// propósito: varia com frequência, turbo e estado de energia da CPU.
//
// Uso:
//
//	go test -run '^$' -bench 'BenchmarkServe|BenchmarkDI' -benchmem -count=3 . \
//	  | go run ./internal/benchcheck
//
// Para regravar o baseline após uma mudança intencional:
//
//	go test ... | go run ./internal/benchcheck -update
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

type metric struct {
	BytesPerOp  int64 `json:"bytes_per_op"`
	AllocsPerOp int64 `json:"allocs_per_op"`
}

type baseline struct {
	GoVersion  string            `json:"go_version"`
	Benchmarks map[string]metric `json:"benchmarks"`
}

type sample struct {
	bytes  []int64
	allocs []int64
}

var (
	benchmarkLine = regexp.MustCompile(`^(Benchmark\S+?)(?:-\d+)?\s+\d+\s+[\d.]+\s+ns/op\s+(\d+)\s+B/op\s+(\d+)\s+allocs/op`)
	gofastName    = regexp.MustCompile(`-\d+$`)
)

func main() {
	var (
		baselinePath = flag.String("baseline", "testdata/benchmarks/baseline.json", "caminho do baseline")
		update       = flag.Bool("update", false, "regrava o baseline com a entrada atual")
		tolerance    = flag.Float64("tolerance", 0.10, "tolerância relativa para B/op")
	)
	flag.Parse()

	if err := run(os.Stdin, *baselinePath, *update, *tolerance); err != nil {
		fmt.Fprintln(os.Stderr, "benchcheck:", err)
		os.Exit(1)
	}
}

func run(input io.Reader, baselinePath string, update bool, tolerance float64) error {
	samples, err := parse(input)
	if err != nil {
		return err
	}
	if len(samples) == 0 {
		return fmt.Errorf("nenhum benchmark encontrado na entrada")
	}

	current := make(map[string]metric, len(samples))
	for name, sample := range samples {
		current[name] = metric{
			BytesPerOp:  median(sample.bytes),
			AllocsPerOp: median(sample.allocs),
		}
	}

	if update {
		return writeBaseline(baselinePath, current)
	}

	base, err := readBaseline(baselinePath)
	if err != nil {
		return err
	}
	return compare(base, current, tolerance)
}

func parse(input io.Reader) (map[string]*sample, error) {
	samples := make(map[string]*sample)
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		match := benchmarkLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		name := gofastName.ReplaceAllString(match[1], "")
		bytesPerOp, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("B/op inválido em %q: %w", line, err)
		}
		allocsPerOp, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("allocs/op inválido em %q: %w", line, err)
		}
		entry, ok := samples[name]
		if !ok {
			entry = &sample{}
			samples[name] = entry
		}
		entry.bytes = append(entry.bytes, bytesPerOp)
		entry.allocs = append(entry.allocs, allocsPerOp)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return samples, nil
}

func median(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	copied := append([]int64(nil), values...)
	sort.Slice(copied, func(i, j int) bool { return copied[i] < copied[j] })
	return copied[len(copied)/2]
}

func readBaseline(path string) (*baseline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lendo baseline: %w", err)
	}
	var base baseline
	if err := json.Unmarshal(data, &base); err != nil {
		return nil, fmt.Errorf("baseline inválido: %w", err)
	}
	if len(base.Benchmarks) == 0 {
		return nil, fmt.Errorf("baseline %s não contém benchmarks", path)
	}
	return &base, nil
}

func writeBaseline(path string, current map[string]metric) error {
	base := baseline{
		GoVersion:  strings.TrimPrefix(goVersion(), "go"),
		Benchmarks: current,
	}
	data, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("gravando baseline: %w", err)
	}
	fmt.Printf("baseline atualizado: %s (%d benchmarks)\n", path, len(current))
	return nil
}

func compare(base *baseline, current map[string]metric, tolerance float64) error {
	names := make([]string, 0, len(base.Benchmarks))
	for name := range base.Benchmarks {
		names = append(names, name)
	}
	sort.Strings(names)

	var failures []string
	fmt.Printf("%-32s %10s %10s %10s %10s\n", "Benchmark", "B/op", "base", "allocs", "base")
	for _, name := range names {
		expected, ok := base.Benchmarks[name]
		if !ok {
			continue
		}
		actual, ok := current[name]
		if !ok {
			failures = append(failures, fmt.Sprintf("%s: benchmark ausente na execução atual", name))
			fmt.Printf("%-32s %10s %10s %10s %10s\n", name, "MISSING", "-", "-", "-")
			continue
		}

		fmt.Printf("%-32s %10d %10d %10d %10d\n", name, actual.BytesPerOp, expected.BytesPerOp, actual.AllocsPerOp, expected.AllocsPerOp)

		if actual.AllocsPerOp > expected.AllocsPerOp {
			failures = append(failures, fmt.Sprintf(
				"%s: allocs/op subiu de %d para %d", name, expected.AllocsPerOp, actual.AllocsPerOp,
			))
		}
		if expected.BytesPerOp > 0 {
			limit := float64(expected.BytesPerOp) * (1 + tolerance)
			if float64(actual.BytesPerOp) > limit {
				failures = append(failures, fmt.Sprintf(
					"%s: B/op subiu de %d para %d (limite %.0f, tolerância %.0f%%)",
					name, expected.BytesPerOp, actual.BytesPerOp, limit, tolerance*100,
				))
			}
		}
	}

	extra := make([]string, 0)
	for name := range current {
		if _, ok := base.Benchmarks[name]; !ok {
			extra = append(extra, name)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		fmt.Printf("\nNovos benchmarks (não bloqueantes, considere adicionar ao baseline): %s\n", strings.Join(extra, ", "))
	}

	if len(failures) > 0 {
		fmt.Fprintln(os.Stderr, "\nRegressões detectadas:")
		for _, failure := range failures {
			fmt.Fprintln(os.Stderr, " -", failure)
		}
		return fmt.Errorf("%d regressão(ões) de alocação", len(failures))
	}
	fmt.Println("\nOK: sem regressões de alocação.")
	return nil
}

// goVersion é uma variável para permitir teste sem depender do runtime real.
var goVersion = func() string { return runtime.Version() }
