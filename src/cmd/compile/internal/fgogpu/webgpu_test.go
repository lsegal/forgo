// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu_test

import (
	"bytes"
	"encoding/json"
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
// to /result once the program exits.
const webgpuPage = `<!doctype html>
<meta charset="utf-8">
<script src="wasm_exec.js"></script>
<script>
(async () => {
	let out = "";
	const post = (code) => fetch("/result", {method: "POST", body: JSON.stringify({code, out})});
	try {
		const dec = new TextDecoder();
		globalThis.fs.writeSync = (fd, buf) => { out += dec.decode(buf); return buf.length; };
		const go = new Go();
		let code = -1;
		go.exit = (c) => { code = c; };
		const {instance} = await WebAssembly.instantiateStreaming(fetch("main.wasm"), go.importObject);
		await go.run(instance);
		await post(code);
	} catch (e) {
		out += "\npage error: " + e + "\n";
		await post(-2);
	}
})();
</script>
`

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
	testenv.MustHaveGoBuild(t)
	require := os.Getenv("FORGO_GPU_REQUIRE_WEBGPU") != ""
	skip := func(format string, args ...any) {
		t.Helper()
		if require {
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
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(runProgram), 0o666); err != nil {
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

	type result struct {
		Code int
		Out  string
	}
	results := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, webgpuPage)
	})
	mux.HandleFunc("/wasm_exec.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(wasmExec)
	})
	mux.HandleFunc("/main.wasm", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/wasm")
		http.ServeFile(w, r, filepath.Join(dir, "main.wasm"))
	})
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		var res result
		if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
			res = result{Code: -3, Out: "bad result: " + err.Error()}
		}
		select {
		case results <- res:
		default:
		}
	})
	// WebGPU needs a secure context, which a loopback http:// origin is.
	srv := httptest.NewServer(mux)
	defer srv.Close()

	args := []string{
		"--headless=new",
		"--no-first-run",
		"--no-default-browser-check",
		"--user-data-dir=" + filepath.Join(dir, "chrome"),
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
	args = append(args, srv.URL+"/")
	browser := exec.Command(chrome, args...)
	var log bytes.Buffer
	browser.Stdout, browser.Stderr = &log, &log
	if err := browser.Start(); err != nil {
		skip("starting %s: %v", chrome, err)
	}
	defer func() {
		browser.Process.Kill()
		browser.Wait()
	}()

	timeout := 5 * time.Minute
	if d, ok := t.Deadline(); ok && time.Until(d)-30*time.Second < timeout {
		timeout = time.Until(d) - 30*time.Second
	}
	var res result
	select {
	case res = <-results:
	case <-time.After(timeout):
		t.Fatalf("no result from the browser after %v; browser output:\n%s", timeout, log.Bytes())
	}
	t.Logf("exit code %d, output:\n%s", res.Code, res.Out)
	if res.Code != 0 {
		t.Fatalf("the program failed in the browser; browser output:\n%s", log.Bytes())
	}
	if !strings.Contains(res.Out, "webgpu: ok") || !strings.Contains(res.Out, "webgpu: shared ok") {
		for _, line := range strings.Split(res.Out, "\n") {
			if strings.HasPrefix(line, "webgpu: ") {
				skip("WebGPU did not run: %s", line)
			}
		}
		t.Fatalf("WebGPU did not run")
	}
}
