// Command harness runs forgo's nogc benchmarks (examples/nogcbench, as
// nogc and as garbage collected code), their best-effort forgo versions
// (bench/nogcopt, built the same two ways) and their Rust counterparts
// (bench/rust) on this machine and writes the results as JSON.
//
//	cd bench
//	forgo run ./harness                     # scale 4, median of 5 runs, results.json
//	forgo run ./harness -impl forgo-nogc-opt,forgo-gc-opt,rust
//	forgo run ./harness -scale 8 -runs 9 -out /tmp/r.json
//	forgo run ./harness -check              # scale 1, one run, checksums only
//
// Both sides are built with the same target-cpu policy (see
// bench/README.md). Each run of a workload is its own process, so peak RSS
// is per workload, and the implementations take turns, so a slow spell on
// the machine hits them all. The harness fails if any implementations'
// checksums for a workload differ.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	scale    = flag.Int("scale", 4, "workload size multiplier, as nogcbench's -scale")
	runs     = flag.Int("runs", 5, "runs of each workload per implementation; the median is reported")
	only     = flag.String("w", "", "comma-separated workloads to run (default all)")
	implList = flag.String("impl", strings.Join(allImpls, ","), "comma-separated implementations to run")
	out      = flag.String("out", "results.json", `JSON results file ("-" for standard output, "" for none)`)
	check    = flag.Bool("check", false, "only check checksums: scale 1, one run, no JSON unless -out is set")
	forgoCmd = flag.String("forgo", "forgo", "forgo command")
)

var (
	workloads = []string{"binarytrees", "rbtree", "deriv", "wordfreq", "mandeltree", "chunks", "trie"}
	allImpls  = []string{"forgo-nogc", "forgo-gc", "forgo-nogc-opt", "forgo-gc-opt", "rust"}
)

// Results is the JSON document the harness writes.
type Results struct {
	Schema     int               `json:"schema"`
	Created    time.Time         `json:"created"`
	Commit     Commit            `json:"commit"`
	Host       Host              `json:"host"`
	Toolchains map[string]string `json:"toolchains"`
	Build      map[string]Build  `json:"build"`
	Scale      int               `json:"scale"`
	Runs       int               `json:"runs"`
	Results    []Result          `json:"results"`
	// ChecksumsMatch reports whether every implementation of every
	// workload produced the same checksum.
	ChecksumsMatch bool `json:"checksums_match"`
}

type Commit struct {
	SHA   string `json:"sha"`
	Dirty bool   `json:"dirty"`
}

type Host struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Kernel string `json:"kernel,omitempty"`
	CPU    string `json:"cpu,omitempty"`
	NumCPU int    `json:"num_cpu"`
}

// Build is how one side was built.
type Build struct {
	Command string            `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
	Flags   string            `json:"flags"`
}

// Result is one workload run by one implementation, summarized by its
// median run (by wall time).
type Result struct {
	Benchmark      string `json:"benchmark"`
	Implementation string `json:"implementation"`
	Scale          int    `json:"scale"`
	// Iterations is how many times the workload ran (each in its own
	// process); the other fields are those of the median run.
	Iterations   int    `json:"iterations"`
	WallNs       int64  `json:"wall_ns"`
	CPUNs        int64  `json:"cpu_ns"`
	PeakRSSBytes int64  `json:"peak_rss_bytes"`
	Allocations  *int64 `json:"allocations"` // not measured by either side yet
	// Checksum is a decimal string: it is a uint64, which JSON numbers
	// do not hold exactly.
	Checksum   string `json:"checksum"`
	ChecksumOK bool   `json:"checksum_ok"`
	Samples    []Run  `json:"samples"`
}

// Run is one process's measurement.
type Run struct {
	WallNs       int64  `json:"wall_ns"`
	CPUNs        int64  `json:"cpu_ns"`
	PeakRSSBytes int64  `json:"peak_rss_bytes"`
	Checksum     string `json:"checksum"`
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "harness:", err)
		os.Exit(1)
	}
}

func run() error {
	outSet := false
	flag.Visit(func(f *flag.Flag) { outSet = outSet || f.Name == "out" })
	if *check {
		*scale, *runs = 1, 1
		if !outSet {
			*out = ""
		}
	}
	if *scale < 1 || *runs < 1 {
		return errors.New("-scale and -runs must be at least 1")
	}
	ws, err := pick(*only, workloads, "workload")
	if err != nil {
		return err
	}
	impls, err := pick(*implList, allImpls, "implementation")
	if err != nil {
		return err
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "nogcbench-harness")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	res := Results{
		Schema:     1,
		Created:    time.Now().UTC(),
		Commit:     commit(root),
		Host:       host(),
		Toolchains: map[string]string{},
		Build:      map[string]Build{},
		Scale:      *scale,
		Runs:       *runs,
	}
	bins := map[string][]string{}
	if slices.ContainsFunc(impls, func(s string) bool { return strings.HasPrefix(s, "forgo-") }) {
		res.Toolchains["forgo"] = firstLine(output(root, nil, *forgoCmd, "version"))
	}
	for _, f := range []struct{ key, dir, suffix string }{
		{"forgo", "examples/nogcbench", ""},
		{"forgo-opt", "bench/nogcopt", "-opt"},
	} {
		nogcImpl, gcImpl := "forgo-nogc"+f.suffix, "forgo-gc"+f.suffix
		if !slices.Contains(impls, nogcImpl) && !slices.Contains(impls, gcImpl) {
			continue
		}
		bin, b, err := buildForgo(root, tmp, f.dir)
		if err != nil {
			return err
		}
		res.Build[f.key] = b
		bins[nogcImpl] = []string{bin}
		bins[gcImpl] = []string{bin, "-gc"}
	}
	if slices.Contains(impls, "rust") {
		bin, b, err := buildRust(root)
		if err != nil {
			return err
		}
		res.Build["rust"] = b
		dir := filepath.Join(root, "bench", "rust")
		res.Toolchains["rustc"] = firstLine(output(dir, nil, "rustc", "--version"))
		res.Toolchains["cargo"] = firstLine(output(dir, nil, "cargo", "--version"))
		bins["rust"] = []string{bin}
	}

	res.ChecksumsMatch = true
	for _, w := range ws {
		samples := map[string][]Run{}
		for i := range *runs {
			for _, impl := range impls {
				r, err := runOnce(bins[impl], w, *scale)
				if err != nil {
					return fmt.Errorf("%s %s: %v", impl, w, err)
				}
				samples[impl] = append(samples[impl], r)
				if *check || *runs == 1 {
					fmt.Fprintf(os.Stderr, "%-14s %-12s %9.1f ms  checksum %s\n", impl, w, float64(r.WallNs)/1e6, r.Checksum)
				} else {
					fmt.Fprintf(os.Stderr, "%-14s %-12s run %d/%d %9.1f ms\n", impl, w, i+1, *runs, float64(r.WallNs)/1e6)
				}
			}
		}
		want := samples[impls[0]][0].Checksum
		for _, impl := range impls {
			s := samples[impl]
			ok := !slices.ContainsFunc(s, func(r Run) bool { return r.Checksum != want })
			if !ok {
				res.ChecksumsMatch = false
				fmt.Fprintf(os.Stderr, "%s: %s checksum %s, want %s (from %s)\n", w, impl, s[0].Checksum, want, impls[0])
			}
			m := median(s)
			res.Results = append(res.Results, Result{
				Benchmark: w, Implementation: impl, Scale: *scale, Iterations: len(s),
				WallNs: m.WallNs, CPUNs: m.CPUNs, PeakRSSBytes: m.PeakRSSBytes,
				Checksum: m.Checksum, ChecksumOK: ok, Samples: s,
			})
		}
	}
	if !*check || *runs > 1 {
		printTable(res, impls)
	}
	if *out != "" {
		data, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if *out == "-" {
			os.Stdout.Write(data)
		} else if err := os.WriteFile(*out, data, 0o666); err != nil {
			return err
		} else {
			fmt.Fprintln(os.Stderr, "wrote", *out)
		}
	}
	if !res.ChecksumsMatch {
		return errors.New("checksums differ")
	}
	if *check {
		fmt.Fprintf(os.Stderr, "checksums match: %d workloads x %s\n", len(ws), strings.Join(impls, ", "))
	}
	return nil
}

// cpuEnv is the target-cpu policy on the forgo side: the same fixed ISA
// level as bench/rust/.cargo/config.toml gives rustc.
func cpuEnv() map[string]string {
	switch runtime.GOARCH {
	case "amd64":
		return map[string]string{"GOAMD64": "v3"}
	case "arm64":
		return map[string]string{"GOARM64": "v8.0"}
	}
	return nil
}

// buildForgo builds the forgo benchmark program in dir, relative to the
// checkout.
func buildForgo(root, tmp, dir string) (string, Build, error) {
	bin := filepath.Join(tmp, filepath.Base(dir)+exe())
	env := cpuEnv()
	args := []string{"build", "-trimpath", "-o", bin, "."}
	cmd := exec.Command(*forgoCmd, args...)
	cmd.Dir = filepath.Join(root, filepath.FromSlash(dir))
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	fmt.Fprintf(os.Stderr, "building %s: %s %s %v\n", dir, *forgoCmd, strings.Join(args, " "), env)
	if err := cmd.Run(); err != nil {
		return "", Build{}, fmt.Errorf("forgo build %s: %v", dir, err)
	}
	return bin, Build{Command: "forgo build -trimpath -o <tmp>/" + filepath.Base(dir) + " . (in " + dir + ")", Env: env, Flags: "default gc flags (forgo has no LTO switch)"}, nil
}

func buildRust(root string) (string, Build, error) {
	dir := filepath.Join(root, "bench", "rust")
	args := []string{"build", "--release", "--locked", "-p", "nogcbench"}
	cmd := exec.Command("cargo", args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	fmt.Fprintln(os.Stderr, "building bench/rust: cargo", strings.Join(args, " "))
	if err := cmd.Run(); err != nil {
		return "", Build{}, fmt.Errorf("cargo build: %v", err)
	}
	cpu := map[string]string{"amd64": "x86-64-v3", "arm64": "generic"}[runtime.GOARCH]
	if cpu == "" {
		cpu = "default"
	}
	return filepath.Join(dir, "target", "release", "nogcbench"+exe()), Build{
		Command: "cargo " + strings.Join(args, " "),
		Flags:   "opt-level=3 lto=fat codegen-units=1 panic=abort target-cpu=" + cpu,
	}, nil
}

// line matches the line both sides print per workload.
var line = regexp.MustCompile(`^\S+\s+(\S+)\s+([\d.]+) ms\s+([\d.]+) ms cpu.*?([\d.]+) MB peak RSS.*checksum (\d+)\s*$`)

func runOnce(bin []string, w string, scale int) (Run, error) {
	args := append(slices.Clone(bin[1:]), "-w", w, "-scale", strconv.Itoa(scale))
	cmd := exec.Command(bin[0], args...)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		return Run{}, err
	}
	m := line.FindStringSubmatch(strings.TrimSpace(string(b)))
	if m == nil || m[1] != w {
		return Run{}, fmt.Errorf("unexpected output %q", b)
	}
	ms := func(s string) int64 { f, _ := strconv.ParseFloat(s, 64); return int64(f * 1e6) }
	mb, _ := strconv.ParseFloat(m[4], 64)
	return Run{WallNs: ms(m[2]), CPUNs: ms(m[3]), PeakRSSBytes: int64(mb * (1 << 20)), Checksum: m[5]}, nil
}

func median(s []Run) Run {
	s = slices.Clone(s)
	slices.SortFunc(s, func(a, b Run) int { return int(a.WallNs - b.WallNs) })
	return s[(len(s)-1)/2]
}

func printTable(res Results, impls []string) {
	fmt.Printf("scale %d, median of %d runs, %s/%s, %s\n\n", res.Scale, res.Runs, res.Host.OS, res.Host.Arch, res.Host.CPU)
	fmt.Print("| workload |")
	for _, i := range impls {
		fmt.Printf(" %s wall | %s peak RSS |", i, i)
	}
	fmt.Print("\n|---|")
	for range impls {
		fmt.Print("---:|---:|")
	}
	fmt.Println()
	for i := 0; i < len(res.Results); i += len(impls) {
		fmt.Printf("| %s |", res.Results[i].Benchmark)
		for _, r := range res.Results[i : i+len(impls)] {
			fmt.Printf(" %.1f ms | %.1f MB |", float64(r.WallNs)/1e6, float64(r.PeakRSSBytes)/(1<<20))
		}
		fmt.Println()
	}
}

func pick(list string, all []string, what string) ([]string, error) {
	if list == "" {
		return all, nil
	}
	var picked []string
	for _, s := range strings.Split(list, ",") {
		if !slices.Contains(all, s) {
			return nil, fmt.Errorf("unknown %s %q (have %s)", what, s, strings.Join(all, ", "))
		}
		picked = append(picked, s)
	}
	return picked, nil
}

// repoRoot finds the forgo checkout from the working directory.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "bench", "rust", "Cargo.toml")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("run the harness from inside the forgo checkout")
		}
		dir = parent
	}
}

func commit(root string) Commit {
	return Commit{
		SHA:   strings.TrimSpace(output(root, nil, "git", "rev-parse", "HEAD")),
		Dirty: strings.TrimSpace(output(root, nil, "git", "status", "--porcelain")) != "",
	}
}

func host() Host {
	h := Host{OS: runtime.GOOS, Arch: runtime.GOARCH, NumCPU: runtime.NumCPU()}
	switch runtime.GOOS {
	case "darwin":
		h.CPU = strings.TrimSpace(output("", nil, "sysctl", "-n", "machdep.cpu.brand_string"))
	case "linux":
		if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, l := range strings.Split(string(b), "\n") {
				if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
					h.CPU = strings.TrimSpace(v)
					break
				}
			}
		}
	case "windows":
		h.CPU = os.Getenv("PROCESSOR_IDENTIFIER")
	}
	if runtime.GOOS != "windows" {
		h.Kernel = strings.TrimSpace(output("", nil, "uname", "-sr"))
	}
	return h
}

// output runs a command and returns its standard output, or "" if it
// fails: the metadata it reads is best effort.
func output(dir string, env []string, name string, args ...string) string {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var b bytes.Buffer
	cmd.Stdout = &b
	if cmd.Run() != nil {
		return ""
	}
	return b.String()
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func exe() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
