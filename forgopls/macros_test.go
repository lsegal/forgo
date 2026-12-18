// Package forgopls tests the forgopls binary that scripts/build-forgopls.sh
// builds. Set FORGOPLS to its path, and GOROOT to the forgo toolchain:
//
//	cd forgopls && FORGOPLS=$GOROOT/bin/forgopls forgo test ./...
package forgopls

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const macrosSrc = `package p

//fgo:macro
func double(x Node) Node {
	return Quote(func() {
		Splice(x) + Splice(x)
	})
}

//fgo:macro
func inc(x Node) Node {
	return Quote(func() {
		Splice(x)++
	})
}

//fgo:macro
func record(name, x Node) Node {
	return Quote(func() {
		Splice(name) := Splice(x)
		save(Splice(name))
	})
}

func save(n int) { saved = n }

var saved int
`

const useSrc = `package p

type point struct{ left, right int }

func Use(pt point, text string) (string, int) {
	result := double(text)
	count := double(pt.left)
	inc(count)
	record(recorded, count)
	return result, count + recorded
}
`

func TestMacroPackage(t *testing.T) {
	s := start(t, map[string]string{"macros.fgo": macrosSrc, "use.fgo": useSrc})
	s.wantDiagnostics("macros.fgo")
	s.wantDiagnostics("use.fgo")

	for _, test := range []struct{ at, want string }{
		{"result :=", "var result string"},
		{"count :=", "var count int"},
		{"text)\n", "var text string"},
		{"left)\n", "field left int"},
		{"recorded\n", "var recorded int"},
		{"double(text)", "func double("},
	} {
		if got := s.hover("use.fgo", test.at); !strings.Contains(got, test.want) {
			t.Errorf("hover at %q: got %q, want %q", test.at, got, test.want)
		}
	}

	for _, test := range []struct{ at, want string }{
		{"double(text)", "macros.fgo:4"},
		{"inc(count)", "macros.fgo:11"},
		{"text)\n", "use.fgo:5"},
		{"left)\n", "use.fgo:3"},
		{"recorded\n", "use.fgo:9"}, // the call that declares it
	} {
		if got := s.locations("textDocument/definition", "use.fgo", test.at); !slices.Equal(got, []string{test.want}) {
			t.Errorf("definition at %q: got %v, want %s", test.at, got, test.want)
		}
	}

	for _, test := range []struct {
		file, at string
		want     []string
	}{
		{"use.fgo", "count :=", []string{"use.fgo:10", "use.fgo:7", "use.fgo:8", "use.fgo:9"}},
		{"use.fgo", "double(text)", []string{"macros.fgo:4", "use.fgo:6", "use.fgo:7"}},
		{"macros.fgo", "save(n", []string{"macros.fgo:21", "macros.fgo:25"}}, // in a template
	} {
		if got := s.locations("textDocument/references", test.file, test.at); !slices.Equal(got, test.want) {
			t.Errorf("references at %q: got %v, want %v", test.at, got, test.want)
		}
	}

	for _, test := range []struct {
		at   string
		want []string
	}{
		{"count :=", []string{"use.fgo:10", "use.fgo:7", "use.fgo:8", "use.fgo:9"}},
		{"text)\n", []string{"use.fgo:5", "use.fgo:6"}},
		{"inc(count)", []string{"macros.fgo:11", "use.fgo:8"}},
	} {
		if got := s.rename("use.fgo", test.at, "renamed"); !slices.Equal(got, test.want) {
			t.Errorf("rename at %q: got edits %v, want %v", test.at, got, test.want)
		}
	}
}

func TestMacroCompletion(t *testing.T) {
	src := strings.Replace(useSrc, "double(pt.left)", "double(pt.)", 1)
	s := start(t, map[string]string{"macros.fgo": macrosSrc, "use.fgo": src})
	if got := s.completion("use.fgo", ")\n\tinc"); !slices.Contains(got, "left") || !slices.Contains(got, "right") {
		t.Errorf("completion in a macro argument: got %v, want left and right", got)
	}

	src = strings.Replace(useSrc, "double(pt.left)", "dou", 1)
	s = start(t, map[string]string{"macros.fgo": macrosSrc, "use.fgo": src})
	if got := s.completion("use.fgo", "\n\tinc"); !slices.Contains(got, "double") {
		t.Errorf("completion of a macro name: got %v, want double", got)
	}
}

func TestMacroErrors(t *testing.T) {
	s := start(t, map[string]string{"macros.fgo": macrosSrc, "use.fgo": `package p

func Use(text string, flag bool) int {
	n := double(len(text) * missing)
	inc(other)
	record(recorded, text)
	return n + double(1+"a")
}

func Value(n int) int { return inc(n) }
`})
	s.wantDiagnostics("macros.fgo")
	s.wantDiagnostics("use.fgo",
		"4:26-4:33: undefined: missing",
		"5:6-5:11: undefined: other",
		"6:9-6:17: cannot use recorded (variable of type string) as int value in argument to save",
		`7:20-7:25: invalid operation: 1 + "a" (mismatched types untyped int and untyped string)`,
		"10:32-10:38: macro inc expands to statements, so it can't be used as an expression",
	)
}

// Errors that a macro reports inside a literal have the range they are about.
func TestMacroReportedErrors(t *testing.T) {
	s := start(t, map[string]string{"macros.fgo": `package p

import "comptime/ast"

//fgo:macro
func check(text ast.Node) ast.Node {
	text.ErrorRange(4, 8, "bad word")
	return text
}
`, "use.fgo": "package p\n\nvar A = check(\"a\\tb word\")\n\nvar B = check(`a\nb\nword and more`)\n"})
	s.wantDiagnostics("macros.fgo")
	s.wantDiagnostics("use.fgo",
		"3:21-3:25: bad word",
		"7:1-7:5: bad word",
	)
}

// The example has a macro call everywhere a function body has room for one.
func TestMacroExample(t *testing.T) {
	src, err := os.ReadFile("../examples/macros/main.fgo")
	if err != nil {
		t.Fatal(err)
	}
	s := start(t, map[string]string{"main.fgo": string(src)})
	s.wantDiagnostics("main.fgo")
}

// Macros can build what they expand to, in package-level declarations too.
func TestMacroNodes(t *testing.T) {
	s := start(t, map[string]string{"main.fgo": `package p

import "comptime/ast"

//fgo:macro
func record(name ast.Node) ast.Node {
	ast.Declare(ast.TypeDecl(ast.Ident("row"), ast.StructType(ast.Field(ast.Ident(name.Value()), ast.Ident("int")))))
	return ast.Composite(ast.Ident("row"))
}

var Rec = record("ID")

func Use() int { return Rec.ID + Rec.Missing }
`})
	s.wantDiagnostics("main.fgo", "13:38-13:45: Rec.Missing undefined (type _row_1 has no field or method Missing)")
	if got := s.hover("main.fgo", "ID +"); !strings.Contains(got, "field ID int") {
		t.Errorf("hover at a generated field: got %q", got)
	}
}

// A server is a running forgopls with a workspace of open files.
type server struct {
	t     *testing.T
	dir   string
	files map[string]string
	in    io.Writer
	msgs  chan message
	id    int

	version int // edits made

	root    string
	open    []string
	env     []string
	stop    func()
	watched map[string][]globPattern // what forgopls asked to watch, by registration
}

type globPattern struct {
	BaseURI string `json:"baseUri"`
	Pattern string `json:"pattern"`
}

type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type span struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type location struct {
	URI   string `json:"uri"`
	Range span   `json:"range"`
}

type diagnostic struct {
	Range   span   `json:"range"`
	Message string `json:"message"`
}

// start starts forgopls for a module with the given files, all open.
func start(t *testing.T, files map[string]string) *server {
	t.Helper()
	all := maps.Clone(files)
	all["go.mod"] = "module example.com/p\n\ngo 1.25\n"
	return startIn(t, ".", t.TempDir(), all, slices.Collect(maps.Keys(files))...)
}

// startIn writes files and starts forgopls in directory root, with the given
// files open and its cache in cache.
func startIn(t *testing.T, root, cache string, files map[string]string, open ...string) *server {
	t.Helper()
	bin := os.Getenv("FORGOPLS")
	if bin == "" {
		t.Skip("FORGOPLS is not set to the path of a built forgopls")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &server{t: t, dir: dir, files: files, root: root, open: open}
	s.env = append(os.Environ(), "GOPLSCACHE="+cache, "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod", "GOWORK=off")
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o777); err != nil {
			t.Fatal(err)
		}
		s.write(name, content)
	}

	s.run()
	t.Cleanup(func() { s.stop() })
	return s
}

// restart calls change while forgopls doesn't run.
func (s *server) restart(change func()) {
	s.t.Helper()
	s.stop()
	change()
	s.run()
}

// run starts forgopls.
func (s *server) run() {
	t := s.t
	t.Helper()
	s.msgs = make(chan message, 100)
	s.watched = map[string][]globPattern{}
	s.version = 0
	cmd := exec.Command(os.Getenv("FORGOPLS"), "serve")
	cmd.Dir = filepath.Join(s.dir, s.root)
	cmd.Env = s.env
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s.in = in
	go s.read(out, s.msgs)
	s.stop = func() {
		s.call("shutdown", nil)
		s.notify("exit", nil)
		in.Close()
		for range s.msgs {
		}
		cmd.Wait()
	}

	s.call("initialize", map[string]any{
		"processId": os.Getpid(),
		"rootUri":   s.uri(s.root),
		"capabilities": map[string]any{
			"window": map[string]any{"workDoneProgress": true},
			"workspace": map[string]any{"didChangeWatchedFiles": map[string]any{
				"dynamicRegistration": true, "relativePatternSupport": true,
			}},
			"textDocument": map[string]any{"hover": map[string]any{"contentFormat": []string{"plaintext"}}},
		},
		"workspaceFolders": []any{map[string]any{"uri": s.uri(s.root), "name": "p"}},
	})
	s.notify("initialized", map[string]any{})
	for _, name := range s.open {
		s.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
			"uri": s.uri(name), "languageId": "go", "version": 1, "text": s.files[name],
		}})
	}
}

func (s *server) write(name, content string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(content), 0o666); err != nil {
		s.t.Fatal(err)
	}
}

// replace replaces old by new in the file, which must not be open.
func (s *server) replace(name, old, new string) {
	s.t.Helper()
	s.write(name, s.replaced(name, old, new))
	s.notify("workspace/didChangeWatchedFiles", map[string]any{
		"changes": []any{map[string]any{"uri": s.uri(name), "type": 2}},
	})
}

// edit replaces old by new in the file, which must be open.
func (s *server) edit(name, old, new string) {
	s.t.Helper()
	s.version++
	s.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": s.uri(name), "version": s.version + 1},
		"contentChanges": []any{map[string]any{"text": s.replaced(name, old, new)}},
	})
}

func (s *server) replaced(name, old, new string) string {
	s.t.Helper()
	if !strings.Contains(s.files[name], old) {
		s.t.Fatalf("%s does not contain %q", name, old)
	}
	s.files[name] = strings.Replace(s.files[name], old, new, 1)
	return s.files[name]
}

func (s *server) uri(name string) string {
	p := filepath.ToSlash(filepath.Join(s.dir, name))
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func (s *server) read(out io.Reader, msgs chan<- message) {
	defer close(msgs)
	r := bufio.NewReader(out)
	for {
		n := 0
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if v, ok := strings.CutPrefix(line, "Content-Length: "); ok {
				n, _ = strconv.Atoi(v)
			}
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		var m message
		if json.Unmarshal(body, &m) == nil {
			msgs <- m
		}
	}
}

func (s *server) send(m map[string]any) {
	m["jsonrpc"] = "2.0"
	body, err := json.Marshal(m)
	if err != nil {
		s.t.Fatal(err)
	}
	fmt.Fprintf(s.in, "Content-Length: %d\r\n\r\n%s", len(body), body)
}

func (s *server) notify(method string, params any) {
	s.send(map[string]any{"method": method, "params": params})
}

// next handles the next message from the server and returns it if it is a
// response.
func (s *server) next(timeout <-chan time.Time) message {
	s.t.Helper()
	for {
		if m := s.wait(timeout); m.Method == "" {
			return m
		}
	}
}

// wait handles the next message from the server and returns it.
func (s *server) wait(timeout <-chan time.Time) message {
	s.t.Helper()
	select {
	case m, ok := <-s.msgs:
		if !ok {
			s.t.Fatal("forgopls exited")
		}
		if m.Method != "" && m.ID != nil {
			// A request, such as workspace/configuration.
			var result any
			switch m.Method {
			case "workspace/configuration":
				result = []any{nil}
			case "client/registerCapability", "client/unregisterCapability":
				s.register(m.Params)
			}
			s.send(map[string]any{"id": m.ID, "result": result})
		}
		return m
	case <-timeout:
		s.t.Fatal("timed out waiting for forgopls")
	}
	panic("unreachable")
}

// register handles the parameters of a request to change what is watched.
func (s *server) register(params json.RawMessage) {
	s.t.Helper()
	var p struct {
		Registrations []struct {
			ID              string `json:"id"`
			RegisterOptions struct {
				Watchers []struct {
					GlobPattern json.RawMessage `json:"globPattern"`
				} `json:"watchers"`
			} `json:"registerOptions"`
		} `json:"registrations"`
		Unregistrations []struct {
			ID string `json:"id"`
		} `json:"unregisterations"` // sic
	}
	if err := json.Unmarshal(params, &p); err != nil {
		s.t.Fatal(err)
	}
	for _, r := range p.Registrations {
		for _, w := range r.RegisterOptions.Watchers {
			var g globPattern
			if json.Unmarshal(w.GlobPattern, &g) == nil { // not just a string
				s.watched[r.ID] = append(s.watched[r.ID], g)
			}
		}
	}
	for _, r := range p.Unregistrations {
		delete(s.watched, r.ID)
	}
}

func (s *server) call(method string, params any) json.RawMessage {
	s.t.Helper()
	result, err := s.try(method, params)
	if err != "" {
		s.t.Errorf("%s: %s", method, err)
	}
	return result
}

// try is like call but returns the server's error.
func (s *server) try(method string, params any) (_ json.RawMessage, err string) {
	s.t.Helper()
	s.id++
	s.send(map[string]any{"id": s.id, "method": method, "params": params})
	timeout := time.After(3 * time.Minute)
	for {
		m := s.next(timeout)
		if string(m.ID) != strconv.Itoa(s.id) {
			continue
		}
		if m.Error != nil {
			return nil, m.Error.Message
		}
		return m.Result, ""
	}
}

// at returns the parameters for a request at the first occurrence of text in
// the file.
func (s *server) at(name, text string) map[string]any {
	s.t.Helper()
	before, _, ok := strings.Cut(s.files[name], text)
	if !ok {
		s.t.Fatalf("%s does not contain %q", name, text)
	}
	return map[string]any{
		"textDocument": map[string]any{"uri": s.uri(name)},
		"position": position{
			Line:      strings.Count(before, "\n"),
			Character: len(before) - strings.LastIndex(before, "\n") - 1,
		},
	}
}

// wantDiagnostics checks the diagnostics for the file, including those from
// analyzers.
func (s *server) wantDiagnostics(name string, want ...string) {
	s.t.Helper()
	if got := s.diagnostics(name); !slices.Equal(got, want) {
		s.t.Errorf("diagnostics for %s:\n\t%s\nwant:\n\t%s", name, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// diagnostics returns the file's diagnostics, sorted by position.
func (s *server) diagnostics(name string) []string {
	s.t.Helper()
	uri := s.uri(name)
	raw := s.call("textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": uri}})
	var report struct {
		Items []diagnostic `json:"items"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		s.t.Fatal(err)
	}
	var got []string
	slices.SortFunc(report.Items, func(a, b diagnostic) int {
		if a.Range.Start.Line != b.Range.Start.Line {
			return a.Range.Start.Line - b.Range.Start.Line
		}
		return a.Range.Start.Character - b.Range.Start.Character
	})
	for _, d := range report.Items {
		r := d.Range
		got = append(got, fmt.Sprintf("%d:%d-%d:%d: %s",
			r.Start.Line+1, r.Start.Character+1, r.End.Line+1, r.End.Character+1, d.Message))
	}
	return got
}

func (s *server) hover(name, text string) string {
	s.t.Helper()
	var h struct {
		Contents struct {
			Value string `json:"value"`
		} `json:"contents"`
	}
	json.Unmarshal(s.call("textDocument/hover", s.at(name, text)), &h)
	return h.Contents.Value
}

// locations returns the result of a definition or references request as
// sorted "file:line" strings.
func (s *server) locations(method, name, text string) []string {
	s.t.Helper()
	params := s.at(name, text)
	params["context"] = map[string]any{"includeDeclaration": true}
	var locs []location
	if err := json.Unmarshal(s.call(method, params), &locs); err != nil {
		s.t.Error(err)
	}
	var out []string
	for _, l := range locs {
		out = append(out, fileLine(l.URI, l.Range))
	}
	slices.Sort(out)
	return out
}

func fileLine(uri string, r span) string {
	return fmt.Sprintf("%s:%d", uri[strings.LastIndex(uri, "/")+1:], r.Start.Line+1)
}

type edit struct {
	Range   span   `json:"range"`
	NewText string `json:"newText"`
}

// renameEdits returns the edits that rename the name at text, by URI.
func (s *server) renameEdits(name, text, newName string) map[string][]edit {
	s.t.Helper()
	params := s.at(name, text)
	params["newName"] = newName
	var res struct {
		Changes         map[string][]edit `json:"changes"`
		DocumentChanges []struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Edits []edit `json:"edits"`
		} `json:"documentChanges"`
	}
	json.Unmarshal(s.call("textDocument/rename", params), &res)
	edits := map[string][]edit{}
	maps.Copy(edits, res.Changes)
	for _, c := range res.DocumentChanges {
		edits[c.TextDocument.URI] = append(edits[c.TextDocument.URI], c.Edits...)
	}
	return edits
}

// rename returns the "file:line" of each edit renaming the name at text.
func (s *server) rename(name, text, newName string) []string {
	s.t.Helper()
	var out []string
	for uri, edits := range s.renameEdits(name, text, newName) {
		for _, e := range edits {
			out = append(out, fileLine(uri, e.Range))
		}
	}
	slices.Sort(out)
	return out
}

// renamed returns the file, which must be ASCII, after renaming the name at
// text.
func (s *server) renamed(name, text, newName string) string {
	s.t.Helper()
	return apply(s.files[name], s.renameEdits(name, text, newName)[s.uri(name)])
}

// apply returns src, which must be ASCII, after edits.
func apply(src string, edits []edit) string {
	lines := strings.SplitAfter(src, "\n")
	offset := func(p position) int { return len(strings.Join(lines[:p.Line], "")) + p.Character }
	slices.SortFunc(edits, func(a, b edit) int { return offset(b.Range.Start) - offset(a.Range.Start) })
	for _, e := range edits {
		src = src[:offset(e.Range.Start)] + e.NewText + src[offset(e.Range.End):]
	}
	return src
}

func (s *server) completion(name, text string) []string {
	s.t.Helper()
	var list struct {
		Items []struct {
			Label string `json:"label"`
		} `json:"items"`
	}
	json.Unmarshal(s.call("textDocument/completion", s.at(name, text)), &list)
	var out []string
	for _, i := range list.Items {
		out = append(out, i.Label)
	}
	return out
}
