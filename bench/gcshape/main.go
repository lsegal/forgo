// Command gcshape runs ordinary allocation-heavy workloads in two shapes,
// serial (one goroutine) and parallel (many goroutines), and reports wall
// time, CPU time and how the garbage collector's CPU time splits between
// assists, dedicated and idle mark workers. It is the general-workload half
// of the GC investigation in README.md; bench/nogcopt's gc build is the
// other half.
//
//	forgo run ./gcshape -w parse -g 1 -n 6
//	forgo run ./gcshape -w http -g 32
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	work  = flag.String("w", "parse", "workload: parse, json, maps or http")
	par   = flag.Int("g", 1, "goroutines; 1 is the serial shape (http: concurrent clients)")
	iters = flag.Int("n", 1, "work multiplier")
	src   = flag.String("src", filepath.Join(runtime.GOROOT(), "src", "go"), "source tree for the parse workload")
)

// cpuTime is the user and system CPU time of the whole process, the GC's
// threads included.
func cpuTime() time.Duration {
	var u syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

var metricNames = []string{
	"/cpu/classes/gc/mark/assist:cpu-seconds",
	"/cpu/classes/gc/mark/dedicated:cpu-seconds",
	"/cpu/classes/gc/mark/idle:cpu-seconds",
	"/cpu/classes/gc/pause:cpu-seconds",
	"/gc/cycles/total:gc-cycles",
}

func readMetrics() []float64 {
	s := make([]metrics.Sample, len(metricNames))
	for i, n := range metricNames {
		s[i].Name = n
	}
	metrics.Read(s)
	v := make([]float64, len(s))
	for i := range s {
		if s[i].Value.Kind() == metrics.KindUint64 {
			v[i] = float64(s[i].Value.Uint64())
		} else {
			v[i] = s[i].Value.Float64()
		}
	}
	return v
}

// parse: go/parser over a source tree, keeping the last 64 ASTs live, as
// a compiler or linter holds a working set of files.

var srcFiles [][]byte

func loadSources(root string) (err error) {
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) (rerr error) {
		err?
		if !d.IsDir() && filepath.Ext(p) == ".go" && !strings.Contains(p, "testdata") {
			srcFiles = append(srcFiles, os.ReadFile(p)?)
		}
		return
	})
	err?
	if len(srcFiles) == 0 {
		throw fmt.Errorf("no Go files under %s", root)
	}
	return
}

func parseWork(id, n int) int {
	keep := make([]*ast.File, 64)
	sum := 0
	for i := 0; i < n; i++ {
		for j, b := range srcFiles {
			if j%*par != id {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), "", b, parser.ParseComments)
			if err == nil {
				keep[(i*len(srcFiles)+j)%len(keep)] = f
				sum += len(f.Decls)
			}
		}
	}
	return sum
}

// json: marshal and unmarshal small trees of records.

type rec struct {
	ID    int               `json:"id"`
	Name  string            `json:"name"`
	Tags  []string          `json:"tags"`
	Attrs map[string]string `json:"attrs"`
	Kids  []rec             `json:"kids,omitempty"`
}

func mkrec(r *rand.Rand, depth int) rec {
	x := rec{ID: r.Int(), Name: strconv.Itoa(r.Int()), Attrs: map[string]string{}}
	for i := 0; i < 4; i++ {
		x.Tags = append(x.Tags, strconv.Itoa(r.Intn(1000)))
		x.Attrs[strconv.Itoa(i)] = strconv.Itoa(r.Int())
	}
	if depth > 0 {
		for i := 0; i < 3; i++ {
			x.Kids = append(x.Kids, mkrec(r, depth-1))
		}
	}
	return x
}

func jsonWork(id, n int) int {
	r := rand.New(rand.NewSource(int64(id)))
	sum := 0
	for i := 0; i < 2000*n / *par; i++ {
		b, err := json.Marshal(mkrec(r, 3))
		if err != nil {
			panic(err)
		}
		var y rec
		if err := json.Unmarshal(b, &y); err != nil {
			panic(err)
		}
		sum += len(y.Kids)
	}
	return sum
}

// maps: a string-keyed cache of byte slices with steady churn.

func mapsWork(id, n int) int {
	r := rand.New(rand.NewSource(int64(id)))
	m := map[string][]byte{}
	sum := 0
	for i := 0; i < 2_000_000*n / *par; i++ {
		k := "k" + strconv.Itoa(r.Intn(200_000))
		if v, ok := m[k]; ok {
			sum += len(v)
			if r.Intn(4) == 0 {
				delete(m, k)
			}
		} else {
			m[k] = make([]byte, 16+r.Intn(256))
		}
	}
	return sum + len(m)
}

// http: a loopback JSON server with -g concurrent clients; reports the
// request latency's 99th percentile.

func httpWork(n int) (lat []time.Duration, err error) {
	ln := net.Listen("tcp", "127.0.0.1:0")?
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		var x rec
		if err := json.NewDecoder(q.Body).Decode(&x); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		x.Kids = append(x.Kids, x)
		json.NewEncoder(w).Encode(x)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	url := "http://" + ln.Addr().String() + "/"
	c := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: *par}}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		next atomic.Int64
		errs []error
	)
	total := int64(5000 * n)
	for g := 0; g < *par; g++ {
		wg.Go(func() {
			r := rand.New(rand.NewSource(int64(g)))
			var local []time.Duration
			var err error
			for err == nil && next.Add(1) <= total {
				err = post(c, url, mkrec(r, 2), &local)
			}
			mu.Lock()
			lat = append(lat, local...)
			errs = append(errs, err)
			mu.Unlock()
		})
	}
	wg.Wait()
	err = errors.Join(errs...)
	return
}

func post(c *http.Client, url string, x rec, lat *[]time.Duration) (err error) {
	b := json.Marshal(x)?
	t := time.Now()
	resp := c.Post(url, "application/json", bytes.NewReader(b))?
	defer resp.Body.Close()
	_ = io.Copy(io.Discard, resp.Body)?
	*lat = append(*lat, time.Since(t))
	return
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gcshape:", err)
		os.Exit(1)
	}
}

func run() (err error) {
	if *par < 1 {
		throw "-g must be at least 1"
	}
	fn := map[string]func(int, int) int{"parse": parseWork, "json": jsonWork, "maps": mapsWork}[*work]
	if fn == nil && *work != "http" {
		throw fmt.Errorf("unknown workload %q", *work)
	}
	if *work == "parse" {
		loadSources(*src)?
	}
	runtime.GC()
	m0, c0, t0 := readMetrics(), cpuTime(), time.Now()
	var sum int
	var lat []time.Duration
	if fn == nil {
		lat = httpWork(*iters)?
		sum = len(lat)
	} else {
		var wg sync.WaitGroup
		var total atomic.Int64
		for g := 0; g < *par; g++ {
			wg.Go(func() { total.Add(int64(fn(g, *iters))) })
		}
		wg.Wait()
		sum = int(total.Load())
	}
	wall, cpu, m1 := time.Since(t0), cpuTime()-c0, readMetrics()
	d := func(i int) float64 { return m1[i] - m0[i] }
	p99 := 0.0
	if len(lat) > 0 {
		slices.Sort(lat)
		p99 = float64(lat[len(lat)*99/100]) / 1e6
	}
	fmt.Printf("%s g=%d procs=%d wall_ms=%.1f cpu_ms=%.1f gcs=%.0f assist_ms=%.1f dedicated_ms=%.1f idle_ms=%.1f pause_ms=%.2f p99_ms=%.3f sum=%d\n",
		*work, *par, runtime.GOMAXPROCS(0), float64(wall)/1e6, float64(cpu)/1e6, d(4),
		d(0)*1e3, d(1)*1e3, d(2)*1e3, d(3)*1e3, p99, sum)
	return
}
