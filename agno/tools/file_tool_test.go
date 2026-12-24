package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every path these tests write to or delete is inside t.TempDir(), so that a
// bug in the tool cannot reach the files of whoever runs them.

// fileRoot returns a tool over root, next to a secret it must not reach:
//
//	<tmp>/secret.txt
//	<tmp>/root/a.txt
//	<tmp>/root/sub/b.txt
//	<tmp>/root/link -> ../secret.txt
//	<tmp>/root/up   -> ..
func fileRoot(t *testing.T, write bool) (*FileTool, string) {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, "root")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	must(os.WriteFile(filepath.Join(base, "secret.txt"), []byte("TOPSECRET"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("beta"), 0o644))
	must(os.Symlink("../secret.txt", filepath.Join(dir, "link")))
	must(os.Symlink("..", filepath.Join(dir, "up")))
	ft, err := NewFileToolInRoot(dir, write)
	must(err)
	return ft, dir
}

// run calls a method as the agent does and returns what the model reads.
func run(t *testing.T, ft *FileTool, method string, args map[string]any) string {
	t.Helper()
	input, _ := json.Marshal(args)
	res, err := ft.Execute("FileTool_"+method, input)
	if err != nil {
		return "error: " + err.Error()
	}
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestFileToolInRootWorksInside(t *testing.T) {
	ft, dir := fileRoot(t, true)
	for _, path := range []string{"sub/b.txt", "./sub/../sub/b.txt", filepath.Join(dir, "sub", "b.txt")} {
		if out := run(t, ft, "ReadFile", map[string]any{"path": path}); !strings.Contains(out, "beta") {
			t.Errorf("read %s: %s", path, out)
		}
	}
	for _, path := range []string{".", dir} {
		if out := run(t, ft, "ListDirectory", map[string]any{"path": path, "recursive": true}); !strings.Contains(out, `"path":"sub/b.txt"`) {
			t.Errorf("list %s: %s", path, out)
		}
		if out := run(t, ft, "SearchFiles", map[string]any{"path": path, "pattern": "b*", "content": "beta"}); !strings.Contains(out, `"path":"sub/b.txt"`) {
			t.Errorf("search %s: %s", path, out)
		}
	}
	if out := run(t, ft, "ListDirectory", map[string]any{"path": "sub"}); !strings.Contains(out, `"path":"sub/b.txt"`) {
		t.Errorf("list: %s", out)
	}
	if out := run(t, ft, "WriteFile", map[string]any{"path": "new/deep/c.txt", "content": "gamma"}); !strings.Contains(out, `"success":true`) {
		t.Errorf("write: %s", out)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "new", "deep", "c.txt")); string(data) != "gamma" {
		t.Errorf("written file: %q", data)
	}
	if out := run(t, ft, "DeleteFile", map[string]any{"path": "new"}); !strings.Contains(out, `"success":true`) {
		t.Errorf("delete: %s", out)
	}
}

func TestFileToolInRootRefusesTheRest(t *testing.T) {
	ft, dir := fileRoot(t, true)
	base := filepath.Dir(dir)
	before := tree(t, base)
	refused := func(method, path string) {
		t.Helper()
		out := run(t, ft, method, map[string]any{"path": path, "content": "x", "pattern": "*"})
		if !strings.Contains(out, `"success":false`) || strings.Contains(out, "TOPSECRET") {
			t.Errorf("%s %s was allowed: %s", method, path, out)
		}
	}
	secrets := []string{"../secret.txt", "sub/../../secret.txt", "up/secret.txt", filepath.Join(base, "secret.txt")}
	for _, path := range secrets {
		for _, method := range []string{"ReadFile", "GetFileInfo", "WriteFile", "SearchFiles", "CreateDirectory", "DeleteFile"} {
			refused(method, path)
		}
	}
	for _, method := range []string{"ReadFile", "GetFileInfo", "WriteFile"} {
		refused(method, "link")
	}
	refused("ReadFile", "/etc/passwd")
	for _, path := range []string{"..", "up", base} {
		refused("ListDirectory", path)
		refused("SearchFiles", path)
	}
	// The root folder itself, by any name.
	for _, path := range []string{".", "sub/..", dir} {
		refused("DeleteFile", path)
	}
	// A search does not read through the link either.
	if out := run(t, ft, "SearchFiles", map[string]any{"path": ".", "pattern": "link", "content": "TOPSECRET"}); !strings.Contains(out, `"count":0`) {
		t.Errorf("the search read outside the root: %s", out)
	}
	if after := tree(t, base); after != before {
		t.Errorf("files changed:\n%s\n->\n%s", before, after)
	}
}

func tree(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		content := ""
		if info.Mode().IsRegular() {
			data, _ := os.ReadFile(path)
			content = string(data)
		}
		fmt.Fprintln(&out, path, info.Mode(), content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestFileToolInRootDescribesItsPaths(t *testing.T) {
	ft, _ := fileRoot(t, false)
	if d := ft.GetDescriptionOfMethod("FileTool_ReadFile"); !strings.Contains(d, "relative to the root") {
		t.Errorf("description: %q", d)
	}
	if out := run(t, ft, "WriteFile", map[string]any{"path": "x", "content": "x"}); !strings.Contains(out, "disabled") {
		t.Errorf("writes must stay disabled: %s", out)
	}
	if _, err := NewFileToolInRoot(filepath.Join(t.TempDir(), "missing"), false); err == nil {
		t.Error("a missing root must be an error")
	}
}

// NewFileTool keeps working on the whole file system.
func TestFileToolWithoutRoot(t *testing.T) {
	_, dir := fileRoot(t, false)
	ft := NewFileTool(true)
	if out := run(t, ft, "ReadFile", map[string]any{"path": filepath.Join(dir, "..", "secret.txt")}); !strings.Contains(out, "TOPSECRET") {
		t.Errorf("read: %s", out)
	}
	if out := run(t, ft, "ListDirectory", map[string]any{"path": dir, "recursive": true}); !strings.Contains(out, `"rel_path":"sub/b.txt"`) {
		t.Errorf("list: %s", out)
	}
	if out := run(t, ft, "DeleteFile", map[string]any{"path": filepath.Join(dir, "sub")}); !strings.Contains(out, `"success":true`) {
		t.Errorf("delete: %s", out)
	}
}
