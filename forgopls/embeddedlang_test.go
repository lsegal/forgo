package forgopls

import (
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
)

// exampleFiles returns the files of a module in examples.
func exampleFiles(t *testing.T, name string) map[string]string {
	t.Helper()
	files := map[string]string{}
	dir := os.DirFS("../examples/" + name)
	err := fs.WalkDir(dir, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(dir, file)
		files[file] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestTypedMacros(t *testing.T) {
	s := start(t, exampleFiles(t, "macrotyped"))
	s.wantDiagnostics("main.fgo")
	for _, test := range []struct{ at, want string }{
		{"r := record", "struct {"},
		{"r.Email", "var r "},
		{"Email, r.Created", "field Email string"},
	} {
		if got := s.hover("main.fgo", test.at); !strings.Contains(got, test.want) {
			t.Errorf("hover at %q: got %q, want %q", test.at, got, test.want)
		}
	}
}

// The languages in examples/embeddedlang are libraries. forgopls knows the
// types of what they return, and reports their errors as the compiler does.
func TestEmbeddedLanguages(t *testing.T) {
	files := exampleFiles(t, "embeddedlang")
	open := []string{"main.fgo"}
	for file := range files {
		if path.Base(file) == "errors.fgo" {
			open = append(open, file)
		}
	}
	if len(open) == 1 {
		t.Fatal("no files with errors")
	}
	cache := t.TempDir()
	for _, name := range []string{"source", "cached"} {
		t.Run(name, func(t *testing.T) {
			s := startIn(t, ".", cache, files, open...)
			s.wantDiagnostics("main.fgo")
			for _, test := range []struct{ at, want string }{
				{"users := ", "var users []struct{ID uuid.UUID; Email string; CreatedAt time.Time}"},
				{"u := range", "var u struct{ID uuid.UUID; Email string; CreatedAt time.Time}"},
				{"Email, u", "field Email string"},
				{"CreatedAt.", "field CreatedAt time.Time"},
				{"Query(ctx", "func sql.Query("},
			} {
				if got := s.hover("main.fgo", test.at); !strings.Contains(strings.ReplaceAll(got, "\n", " "), test.want) {
					t.Errorf("hover at %q: got %q, want %q", test.at, got, test.want)
				}
			}
			for _, file := range open[1:] {
				var got strings.Builder
				for _, d := range s.diagnostics(file) {
					// The compiler has no ends.
					rng, msg, _ := strings.Cut(d, ": ")
					start, _, _ := strings.Cut(rng, "-")
					got.WriteString(start + ": " + msg + "\n")
				}
				if want := files[path.Dir(file)+"/want"]; got.String() != want {
					t.Errorf("diagnostics for %s:\n%s\nwant:\n%s", file, &got, want)
				}
			}
		})
	}
}
