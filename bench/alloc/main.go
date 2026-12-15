// Command alloc runs general allocation-heavy workloads and reports the
// costs that matter when studying the runtime allocator's slow paths: CPU
// time split into user and system, minor page faults, mean and peak RSS,
// and GC counts. See README.md for how it was used and what it found.
//
// The workloads are ordinary programs, not the nogc benchmarks:
//
//   - typecheck: parse and type-check several standard library packages
//     from source with go/types, a compiler-like steady heap.
//   - json: build a tree of records, then marshal and unmarshal it, a heap
//     that swings between a few MB and tens of MB every GC cycle, like a
//     server handling batches of requests.
//   - text: tokenize the standard library sources into a word-count map,
//     mostly short strings and map growth.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"syscall"
	"time"
)

var (
	workload = flag.String("w", "typecheck", "workload: typecheck, json or text")
	iters    = flag.Int("n", 3, "iterations")
	cpuprof  = flag.String("cpuprofile", "", "write a CPU profile to this file")
	srcRoot  = flag.String("root", filepath.Join(runtime.GOROOT(), "src"), "Go source tree the workloads read")
)

func typecheck() (n int, err error) {
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	notTest := func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }
	for _, dir := range []string{"net/http", "go/types", "encoding/json", "fmt", "regexp", "text/template", "crypto/tls"} {
		pkgs := parser.ParseDir(fset, filepath.Join(*srcRoot, dir), notTest, parser.ParseComments)?
		for _, p := range pkgs {
			var files []*ast.File
			for _, f := range p.Files {
				files = append(files, f)
			}
			conf := types.Config{Importer: imp, Error: func(error) {}}
			info := &types.Info{
				Types: map[ast.Expr]types.TypeAndValue{},
				Defs:  map[*ast.Ident]types.Object{},
				Uses:  map[*ast.Ident]types.Object{},
			}
			conf.Check(dir, fset, files, info)
			n += len(info.Types)
		}
	}
	return
}

type record struct {
	ID    int               `json:"id"`
	Name  string            `json:"name"`
	Tags  []string          `json:"tags"`
	Attrs map[string]string `json:"attrs"`
	Kids  []*record         `json:"kids,omitempty"`
	Score float64           `json:"score"`
}

func tree(depth, i int) *record {
	r := &record{
		ID:    i,
		Name:  fmt.Sprintf("node-%d-%d", depth, i),
		Tags:  []string{"a", "bb", strings.Repeat("c", i%40)},
		Attrs: map[string]string{"k": "v", "depth": fmt.Sprint(depth)},
		Score: float64(i) * 1.5,
	}
	if depth > 0 {
		for j := range 5 {
			r.Kids = append(r.Kids, tree(depth-1, i*5+j))
		}
	}
	return r
}

func jsonRoundTrip() (n int, err error) {
	for k := range 4 {
		b := json.Marshal(tree(6, k))?
		var typed record
		json.Unmarshal(b, &typed)?
		var untyped any
		json.Unmarshal(b, &untyped)?
		n += len(b)
	}
	return
}

func sourceDirs() []string {
	var dirs []string
	filepath.WalkDir(*srcRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if b := d.Name(); b == "testdata" || b == "vendor" || b == "cmd" || strings.HasPrefix(b, ".") {
			return filepath.SkipDir
		}
		dirs = append(dirs, p)
		return nil
	})
	sort.Strings(dirs)
	return dirs[:min(len(dirs), 400)]
}

func wordCount() (n int, err error) {
	counts := map[string]int{}
	var buf bytes.Buffer
	for _, dir := range sourceDirs() {
		entries := os.ReadDir(dir)?
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			b := os.ReadFile(filepath.Join(dir, e.Name()))?
			for line := range strings.SplitSeq(string(b), "\n") {
				for w := range strings.FieldsSeq(line) {
					counts[strings.ToLower(w)]++
				}
				buf.WriteString(strings.ReplaceAll(line, "\t", "    "))
			}
			buf.Reset()
		}
	}
	return len(counts), nil
}

// sampleRSS reads the resident set size every 5ms until stop is closed,
// then sends the mean and peak in MiB. It needs /proc (Linux); elsewhere
// it sends zeros and the report falls back to getrusage's peak.
func sampleRSS(stop <-chan struct{}, out chan<- [2]float64) {
	var sum, peak, n float64
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			if n > 0 {
				sum /= n
			}
			out <- [2]float64{sum, peak}
			return
		case <-tick.C:
			b, err := os.ReadFile("/proc/self/statm")
			if err != nil {
				continue
			}
			var size, resident float64
			fmt.Sscan(string(b), &size, &resident)
			mib := resident * float64(os.Getpagesize()) / (1 << 20)
			sum += mib
			n++
			peak = max(peak, mib)
		}
	}
}

func run() (err error) {
	var fn func() (int, error)
	switch *workload {
	case "typecheck":
		fn = typecheck
	case "json":
		fn = jsonRoundTrip
	case "text":
		fn = wordCount
	default:
		throw fmt.Errorf("unknown workload %q", *workload)
	}
	if *cpuprof != "" {
		f := os.Create(*cpuprof)?
		defer f.Close()
		pprof.StartCPUProfile(f)?
		defer pprof.StopCPUProfile()
	}

	stop, rss := make(chan struct{}), make(chan [2]float64, 1)
	go sampleRSS(stop, rss)
	start := time.Now()
	sum := 0
	for range *iters {
		sum += fn()?
	}
	elapsed := time.Since(start)
	close(stop)
	r := <-rss

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)?
	maxRSS := float64(ru.Maxrss) / 1024 // KiB on Linux
	if runtime.GOOS == "darwin" {
		maxRSS /= 1024 // bytes on macOS
	}
	fmt.Printf("%s n=%d wall=%v checksum=%d\n", *workload, *iters, elapsed.Round(time.Millisecond), sum)
	fmt.Printf("cpu user=%.2fs sys=%.2fs minflt=%d\n", seconds(ru.Utime), seconds(ru.Stime), ru.Minflt)
	fmt.Printf("rss mean=%.1fMiB peak=%.1fMiB maxrss=%.1fMiB\n", r[0], r[1], maxRSS)
	fmt.Printf("gc n=%d totalalloc=%dMiB heapsys=%dMiB released=%dMiB\n", ms.NumGC, ms.TotalAlloc>>20, ms.HeapSys>>20, ms.HeapReleased>>20)
	return
}

func seconds(tv syscall.Timeval) float64 { return float64(tv.Nano()) / 1e9 }

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "alloc:", err)
		os.Exit(1)
	}
}
