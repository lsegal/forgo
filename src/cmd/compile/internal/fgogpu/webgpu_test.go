// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"internal/testenv"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// webgpuPage runs main.wasm with wasm_exec.js, capturing what the program
// writes to standard output and error, and posts it with the exit code
// to /result once the program exits. Loaded is false in the result when
// the page could not start the program. It requests /ping every second, so
// that the server can tell a slow program from a page that went silent.
const webgpuPage = `<!doctype html>
<meta charset="utf-8">
<script src="wasm_exec.js"></script>
<script>
(async () => {
	let out = "", loaded = false;
	setInterval(() => fetch("/ping").catch(() => {}), 1000);
	const post = async (code) => {
		const body = JSON.stringify({loaded, code, out});
		// Requests fail while Chrome restarts its network service.
		for (;;) {
			try {
				await fetch("/result", {method: "POST", body});
				return;
			} catch (e) {
				await new Promise((resolve) => setTimeout(resolve, 1000));
			}
		}
	};
	let code = -1;
	try {
		const dec = new TextDecoder();
		globalThis.fs.writeSync = (fd, buf) => { out += dec.decode(buf); return buf.length; };
		const go = new Go();
		go.exit = (c) => { code = c; };
		const {instance} = await WebAssembly.instantiateStreaming(fetch("main.wasm"), go.importObject);
		loaded = true;
		await go.run(instance);
	} catch (e) {
		out += "\npage error: " + e + "\n";
		code = -2;
	}
	await post(code);
})();
</script>
`

// A pageResult is what webgpuPage posts to /result.
type pageResult struct {
	Loaded bool
	Code   int
	Out    string
}

// A pageRunner runs webgpuPage in a browser.
//
// Chrome sometimes loses its network service while it starts, and on its
// own it never reloads a page whose requests were lost with it. Such a page
// sends nothing more, so run starts a new browser when one goes silent,
// exits, or cannot load the program. It does not retry a program that ran,
// whatever its result.
type pageRunner struct {
	wasmExec []byte                     // wasm_exec.js
	wasm     string                     // path of main.wasm
	command  func(url string) *exec.Cmd // returns a command that opens url in a new browser
	attempts int                        // how many browsers to try
	stall    time.Duration              // how long a page may send no request
	timeout  time.Duration              // limit for all attempts together
}

// run returns the program's result and the output of the browser it ran in.
// The error describes every failed attempt. It wraps errBrowserStart when a
// browser could not be started at all.
func (p *pageRunner) run(t *testing.T) (res pageResult, log string, err error) {
	deadline := time.Now().Add(p.timeout)
	var errs []error
	for i := range p.attempts {
		res, log, err = p.try(deadline)
		if err == nil {
			return res, log, nil
		}
		err = fmt.Errorf("browser %d: %w; browser output:\n%s", i+1, err, log)
		errs = append(errs, err)
		if errors.Is(err, errBrowserStart) || !time.Now().Before(deadline) {
			break
		}
		t.Log(err)
	}
	return pageResult{}, "", errors.Join(errs...)
}

var errBrowserStart = errors.New("cannot start the browser")

// try runs the page in one new browser.
func (p *pageRunner) try(deadline time.Time) (res pageResult, log string, err error) {
	results := make(chan pageResult, 1)
	progress := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, webgpuPage)
	})
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/wasm_exec.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(p.wasmExec)
	})
	mux.HandleFunc("/main.wasm", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/wasm")
		http.ServeFile(w, r, p.wasm)
	})
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		var res pageResult
		if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
			// The connection broke; the page posts the result again.
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case results <- res:
		default:
		}
	})
	// WebGPU needs a secure context, which a loopback http:// origin is.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Chrome asks for /favicon.ico even after the page's own
		// requests were lost.
		if r.URL.Path != "/favicon.ico" {
			select {
			case progress <- struct{}{}:
			default:
			}
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	defer srv.CloseClientConnections()

	browser := p.command(srv.URL + "/")
	var buf bytes.Buffer
	browser.Stdout, browser.Stderr = &buf, &buf
	// Chrome's updater inherits the output and can outlive the browser.
	browser.WaitDelay = 10 * time.Second
	if err := browser.Start(); err != nil {
		return res, "", fmt.Errorf("%w: %v", errBrowserStart, err)
	}
	exited := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		exited <- browser.Wait()
	}()
	defer func() {
		browser.Process.Kill()
		<-done // buf is complete and safe to read
		log = buf.String()
	}()

	timeout := time.After(time.Until(deadline))
	stalled := time.NewTimer(p.stall)
	defer stalled.Stop()
	for {
		select {
		case res = <-results:
			if !res.Loaded {
				return res, "", fmt.Errorf("the page could not load the program: %s", strings.TrimSpace(res.Out))
			}
			return res, "", nil
		case <-progress:
			stalled.Reset(p.stall)
		case err := <-exited:
			// The result may have arrived just before the exit.
			select {
			case res = <-results:
				if res.Loaded {
					return res, "", nil
				}
			default:
			}
			return res, "", fmt.Errorf("the browser exited without a result: %v", err)
		case <-stalled.C:
			return res, "", fmt.Errorf("no request from the page for %v", p.stall)
		case <-timeout:
			return res, "", errors.New("timed out waiting for a result")
		}
	}
}

// findChrome returns the path of a Chrome or Chromium binary: the one
// named by FORGO_CHROME, or one found on PATH or at the usual macOS
// location.
func findChrome() string {
	if p := os.Getenv("FORGO_CHROME"); p != "" {
		return p
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	if runtime.GOOS == "darwin" {
		p := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// TestGPURunWebGPU builds runProgram for js/wasm and runs it in a
// headless Chrome with WebGPU enabled, so its kernels run on the WebGPU
// device and are compared with the CPU device. It skips when there is no
// Chrome or the browser offers no WebGPU adapter, unless
// FORGO_GPU_REQUIRE_WEBGPU is set.
func TestGPURunWebGPU(t *testing.T) {
	out := runWebGPU(t, runProgram)
	if !strings.Contains(out, "webgpu: ok") || !strings.Contains(out, "webgpu: shared ok") {
		skipWebGPU(t, out)
		t.Fatalf("WebGPU did not run")
	}
}

// TestGPURenderWebGPU runs renderProgram the same way, so its pipelines
// draw on the WebGPU device and the image is compared with the
// reference.
func TestGPURenderWebGPU(t *testing.T) {
	out := runWebGPU(t, renderProgram)
	if !strings.Contains(out, "webgpu: render ok") {
		skipWebGPU(t, out)
		t.Fatalf("WebGPU did not render")
	}
}

// TestGPUDepthWebGPU runs depthProgram the same way, so it draws with a
// depth buffer on the WebGPU device.
func TestGPUDepthWebGPU(t *testing.T) {
	out := runWebGPU(t, depthProgram)
	if !strings.Contains(out, "webgpu: depth ok") {
		skipWebGPU(t, out)
		t.Fatalf("WebGPU did not draw with depth")
	}
}

// requireWebGPU reports whether the WebGPU tests must run rather than
// skip.
func requireWebGPU() bool { return os.Getenv("FORGO_GPU_REQUIRE_WEBGPU") != "" }

// skipWebGPU skips the test when the program's output says the browser
// has no WebGPU device, unless FORGO_GPU_REQUIRE_WEBGPU is set.
func skipWebGPU(t *testing.T, out string) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "webgpu: ") && !strings.HasPrefix(line, "webgpu: ok") && !strings.HasPrefix(line, "webgpu: shared ok") && !strings.HasPrefix(line, "webgpu: render ok") && !strings.HasPrefix(line, "webgpu: depth ok") {
			if requireWebGPU() {
				t.Fatalf("WebGPU did not run: %s", line)
			}
			t.Skipf("WebGPU did not run: %s", line)
		}
	}
}

// runWebGPU builds program for js/wasm, runs it in a headless Chrome with
// WebGPU enabled and returns its output. It skips when there is no
// Chrome, unless FORGO_GPU_REQUIRE_WEBGPU is set, and fails when the
// program does.
func runWebGPU(t *testing.T, program string) string {
	testenv.MustHaveGoBuild(t)
	skip := func(format string, args ...any) {
		t.Helper()
		if requireWebGPU() {
			t.Fatalf(format, args...)
		}
		t.Skipf(format, args...)
	}
	chrome := findChrome()
	if chrome == "" {
		skip("no Chrome or Chromium found (set FORGO_CHROME)")
	}
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module gpurun\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(program), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", "main.wasm", ".")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOOS=js", "GOARCH=wasm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building for js/wasm: %v\n%s", err, out)
	}
	wasmExec, err := os.ReadFile(filepath.Join(testenv.GOROOT(t), "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		t.Fatal(err)
	}

	timeout := 5 * time.Minute
	if d, ok := t.Deadline(); ok {
		timeout = min(timeout, time.Until(d)-30*time.Second)
	}
	runner := &pageRunner{
		wasmExec: wasmExec,
		wasm:     filepath.Join(dir, "main.wasm"),
		attempts: 3,
		stall:    time.Minute,
		timeout:  timeout,
		command: func(url string) *exec.Cmd {
			args := []string{
				"--headless=new",
				"--no-first-run",
				"--no-default-browser-check",
				"--user-data-dir=" + t.TempDir(),
				"--enable-unsafe-webgpu",
				// Let Chrome fall back to SwiftShader, its software adapter,
				// on machines without a GPU, such as CI runners.
				"--enable-unsafe-swiftshader",
			}
			if runtime.GOOS == "linux" {
				// Chrome's sandbox needs user namespaces, which many CI hosts
				// disable; the page is our own.
				args = append(args, "--no-sandbox", "--enable-features=Vulkan")
			}
			return exec.Command(chrome, append(args, url)...)
		},
	}
	res, log, err := runner.run(t)
	if errors.Is(err, errBrowserStart) {
		skip("%v", err)
	}
	if err != nil {
		t.Fatalf("no result from the browser:\n%v", err)
	}
	t.Logf("exit code %d, output:\n%s", res.Code, res.Out)
	if res.Code != 0 {
		t.Fatalf("the program failed in the browser; browser output:\n%s", log)
	}
	return res.Out
}

// TestPageRunner checks which browser failures pageRunner recovers from,
// with this test binary as the browser (see TestFakeBrowser).
func TestPageRunner(t *testing.T) {
	testenv.MustHaveExec(t)
	t.Parallel()
	for _, tt := range []struct {
		name     string
		browsers string // what each browser does
		stall    time.Duration
		code     int    // exit code of the program
		err      string // or the error
	}{
		{name: "ok", browsers: "ok"},
		{name: "silent", browsers: "silent ok", stall: 10 * time.Second},
		{name: "silent after loading", browsers: "loaded ok", stall: 10 * time.Second},
		{name: "exit", browsers: "exit ok"},
		{name: "load error", browsers: "loaderror ok"},
		{name: "slow", browsers: "slow exit exit", stall: 10 * time.Second},
		{name: "wrong result", browsers: "wrong ok ok", code: 1},
		{name: "always silent", browsers: "silent silent silent", stall: time.Second, err: "browser 3: no request from the page"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			browsers := strings.Fields(tt.browsers)
			started := 0
			runner := &pageRunner{
				wasm:     "webgpu_test.go", // any file
				attempts: len(browsers),
				stall:    cmp.Or(tt.stall, time.Minute),
				timeout:  2 * time.Minute,
				command: func(url string) *exec.Cmd {
					cmd := exec.Command(testenv.Executable(t), "-test.run=^TestFakeBrowser$")
					cmd.Env = append(cmd.Environ(), "FORGO_FAKE_BROWSER="+browsers[started], "FORGO_FAKE_BROWSER_URL="+url)
					started++
					return cmd
				},
			}
			res, _, err := runner.run(t)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("got error %v, want one containing %q", err, tt.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !res.Loaded || res.Code != tt.code {
				t.Errorf("got result %+v, want exit code %d", res, tt.code)
			}
			if tt.code != 0 && started != 1 {
				t.Errorf("started %d browsers for a program that failed, want 1", started)
			}
		})
	}
}

// TestFakeBrowser is not a test: TestPageRunner runs it as a browser that
// behaves as FORGO_FAKE_BROWSER says.
func TestFakeBrowser(t *testing.T) {
	mode, url := os.Getenv("FORGO_FAKE_BROWSER"), os.Getenv("FORGO_FAKE_BROWSER_URL")
	if mode == "" {
		t.Skip("only runs as a child of TestPageRunner")
	}
	get := func(path string) {
		resp, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	post := func(res pageResult) {
		body, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(url+"result", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	get("")
	switch mode {
	case "ok":
		post(pageResult{Loaded: true})
	case "wrong":
		post(pageResult{Loaded: true, Code: 1})
	case "loaderror":
		post(pageResult{Code: -2, Out: "page error: TypeError: Failed to fetch"})
	case "exit":
		os.Exit(3)
	case "slow": // runs for longer than the stall limit
		for range 15 {
			time.Sleep(time.Second)
			get("ping")
		}
		post(pageResult{Loaded: true})
	case "loaded":
		get("main.wasm")
		time.Sleep(5 * time.Minute)
	case "silent":
		time.Sleep(5 * time.Minute)
	default:
		t.Fatalf("unknown mode %q", mode)
	}
}
