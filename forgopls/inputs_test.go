package forgopls

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Kinds of changes in workspace/didChangeWatchedFiles.
const (
	created = 1
	changed = 2
	deleted = 3
)

// fileChanged tells forgopls about a change on disk, once it has asked for
// changes of that file or directory.
func (s *server) fileChanged(name string, kind int) {
	s.t.Helper()
	s.waitWatched(name)
	s.notify("workspace/didChangeWatchedFiles", map[string]any{
		"changes": []any{map[string]any{"uri": s.uri(name), "type": kind}},
	})
}

// waitWatched waits until forgopls has asked to be told about changes to name.
func (s *server) waitWatched(name string) {
	s.t.Helper()
	timeout := time.After(3 * time.Minute)
	for !s.watches(name) {
		s.wait(timeout)
	}
}

func (s *server) watches(name string) bool {
	for _, list := range s.watched {
		for _, p := range list {
			rest, ok := strings.CutPrefix(s.uri(name), p.BaseURI+"/")
			if match, _ := path.Match(p.Pattern, rest); ok && p.BaseURI != "" && match {
				return true
			}
		}
	}
	return false
}

func (s *server) add(name, content string) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(s.dir, name)), 0o777); err != nil {
		s.t.Fatal(err)
	}
	s.write(name, content)
	s.fileChanged(name, created)
}

func (s *server) remove(name string) {
	s.t.Helper()
	if err := os.RemoveAll(filepath.Join(s.dir, name)); err != nil {
		s.t.Fatal(err)
	}
	s.fileChanged(name, deleted)
}

// The errors in a query are those for the migrations as they are now, without
// an edit to a Go file.
func TestInputs(t *testing.T) {
	files := exampleFiles(t, "embeddedlang")
	s := startIn(t, ".", t.TempDir(), files, "main.fgo")
	check := func(want string) {
		t.Helper()
		got := strings.Join(s.diagnostics("main.fgo"), "\n")
		if want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("diagnostics for main.fgo:\n%s\nwant %q", got, want)
		}
	}
	const (
		noEmail = "unknown column email in table users"
		users   = "migrations/0001_users.sql"
		drop    = "migrations/0003.sql"
	)
	check("")

	s.add(drop, "ALTER TABLE users DROP COLUMN email;\n")
	check(noEmail)

	s.write(drop, "ALTER TABLE users DROP COLUMN age;\n")
	s.fileChanged(drop, changed)
	check("")

	s.write(drop, "ALTER TABLE users DROP COLUMN email;\n")
	s.fileChanged(drop, changed)
	check(noEmail)

	s.remove(drop)
	check("")

	s.write(users, strings.Replace(files[users], "email text", "email integer", 1))
	s.fileChanged(users, changed)
	check("")
	if got := s.hover("main.fgo", "Email, u"); !strings.Contains(got, "field Email int") {
		t.Errorf("hover on Email: got %q, want an integer", got)
	}

	// Editors need not list the files of a directory that is gone.
	s.remove("migrations")
	check("migrations")
	for _, name := range []string{users, "migrations/0002_soft_delete.sql"} {
		s.add(name, files[name])
	}
	check("")

	// A change while forgopls doesn't run.
	s.restart(func() { s.write(drop, "ALTER TABLE users DROP COLUMN email;\n") })
	check(noEmail)
	s.restart(func() {})
	check(noEmail)
	s.restart(func() { os.Remove(filepath.Join(s.dir, drop)) })
	check("")
}

// inputFiles has packages that use a file through constants of the packages
// they import, and one that doesn't.
var inputFiles = map[string]string{
	"go.mod": "module example.com/p\n\ngo 1.25\n",
	"read/read.fgo": `package read

import "comptime/embed"

//fgo:comptime
func text(name string) string {
	if !embed.Exists(name) {
		return "none"
	}
	return embed.ReadFile(name)
}

const Text = text("text.txt")
`,
	"read/text.txt": "abc",
	"mid/mid.fgo": `package mid

import "example.com/p/read"

const Len = len(read.Text)
`,
	"use/use.fgo": `package use

import "example.com/p/mid"

var _ [3]int = [mid.Len]int{}
`,
	"plain/plain.fgo": `package plain

import "fmt"

func Print() { fmt.Println("plain") }
`,
}

// Importing packages depend on what the constants they use were computed from.
func TestImportedInputs(t *testing.T) {
	for _, open := range [][]string{
		{"use/use.fgo"},
		{"read/read.fgo", "mid/mid.fgo", "use/use.fgo"},
	} {
		t.Run(path.Dir(open[0]), func(t *testing.T) {
			s := startIn(t, ".", t.TempDir(), maps.Clone(inputFiles), open...)
			const want4 = "5:16-5:30: cannot use [mid.Len]int{} (value of type [4]int) as [3]int value in variable declaration"
			s.wantDiagnostics("use/use.fgo")

			s.write("read/text.txt", "abcd")
			s.fileChanged("read/text.txt", changed)
			s.wantDiagnostics("use/use.fgo", want4)

			// Nothing but the Go file changes, and the imports are kept.
			s.edit("use/use.fgo", "[3]int", "[4]int")
			s.wantDiagnostics("use/use.fgo")
			s.edit("use/use.fgo", "[4]int", "[3]int")
			s.wantDiagnostics("use/use.fgo", want4)

			s.write("read/text.txt", "abc")
			s.fileChanged("read/text.txt", changed)
			s.wantDiagnostics("use/use.fgo")

			// The file is read only if it exists.
			s.remove("read/text.txt")
			s.wantDiagnostics("use/use.fgo", want4)
			s.add("read/text.txt", "ab")
			s.wantDiagnostics("use/use.fgo", strings.Replace(want4, "[4]", "[2]", 1))

			s.restart(func() { s.write("read/text.txt", "abc") })
			s.wantDiagnostics("use/use.fgo")
		})
	}
}

// Packages that read no files have no list of inputs, and keep their results.
func TestInputsOfOthers(t *testing.T) {
	cache := t.TempDir()
	s := startIn(t, ".", cache, maps.Clone(inputFiles), "use/use.fgo", "plain/plain.fgo")
	s.wantDiagnostics("use/use.fgo")
	s.wantDiagnostics("plain/plain.fgo")
	s.waitWatched("read/text.txt")

	// entries returns the names of the entries of a kind in the cache.
	entries := func(kind string) (names []string) {
		filepath.WalkDir(cache, func(name string, d fs.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(name, "-"+kind) {
				names = append(names, filepath.Base(name))
			}
			return nil
		})
		return names
	}
	// results waits for forgopls to have written its results, and returns how
	// many entries of a kind there are.
	results := func(kind string) int {
		last := -1
		for same := 0; same < 4; time.Sleep(500 * time.Millisecond) {
			n := len(entries(kind))
			if n == last {
				same++
			} else {
				same = 0
			}
			last = n
		}
		return last
	}
	if got := results("comptimeinputs"); got != 4 {
		t.Errorf("%d packages have lists of inputs, want 4: comptime/embed, read, mid and use", got)
	}
	before := results("diagnostics")

	s.write("read/text.txt", "abd")
	s.fileChanged("read/text.txt", changed)
	s.wantDiagnostics("use/use.fgo")
	s.wantDiagnostics("plain/plain.fgo")
	if got := results("diagnostics") - before; got != 3 {
		t.Errorf("%d new results after a change to an input, want 3: read, mid and use", got)
	}
}
