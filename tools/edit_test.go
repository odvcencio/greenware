package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditPreservesCommentsAndValidates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "post.gw")
	src := `greenware 1

// Keep this comment intact!
asset post {
  title = "Post"
  root = post
  length = m
  angle = deg
  up = y
  forward = -z
}

param height : length = 1.2m in 0.5m..2m
let half = height / 2

material paint = pbr {
  base = #aa3322
  roughness = 0.5
  metallic = 0
}

part post {
  material = paint
  // Inner shape comment
  cylinder shaft {
    at = (0, half, 0)
    radius = 0.05m
    height = height
    caps = on
  }
}

output main {
  file = "post.glb"
}
`
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := Edit([]string{
		path,
		"--set", "param.height=1.75m",
		"--set", "material.paint.roughness=0.25",
		"--set", "post/shaft.segments=32",
		"--write",
		"--json",
	}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("edit failed code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep editReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !rep.OK || !rep.Written || len(rep.Edits) != 3 {
		t.Fatalf("unexpected edit report: %+v", rep)
	}
	gotBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "// Keep this comment intact!") || !strings.Contains(got, "// Inner shape comment") {
		t.Fatalf("comments were not preserved:\n%s", got)
	}
	if !strings.Contains(got, "param height : length = 1.75m in 0.5m..2m") {
		t.Fatalf("param edit missing:\n%s", got)
	}
	if !strings.Contains(got, "roughness = 0.25") {
		t.Fatalf("material edit missing:\n%s", got)
	}
	if !strings.Contains(got, "segments = 32") {
		t.Fatalf("inserted field missing:\n%s", got)
	}

	// Out-of-range edit must fail validation and NOT overwrite file unless --force.
	out.Reset()
	errBuf.Reset()
	code = Edit([]string{path, "--set", "param.height=9m", "--write", "--json"}, &out, &errBuf)
	if code != ExitFindings {
		t.Fatalf("expected ExitFindings for out-of-range param, got %d", code)
	}
	afterBad, _ := os.ReadFile(path)
	if !bytes.Equal(afterBad, gotBytes) {
		t.Fatalf("file was overwritten despite validation failure")
	}

	// Test --import, --insert, and --delete preserving comments!
	out.Reset()
	errBuf.Reset()
	code = Edit([]string{
		path,
		"--import", "std/hardware=hw",
		"--insert", "post=sphere finial { at = (0m, height, 0m) radius = 0.08m }",
		"--write",
		"--json",
	}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("insert/import failed: code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	afterInsBytes, _ := os.ReadFile(path)
	afterIns := string(afterInsBytes)
	if !strings.Contains(afterIns, `import "std/hardware" as hw`) ||
		!strings.Contains(afterIns, "sphere finial") ||
		!strings.Contains(afterIns, "// Keep this comment intact!") {
		t.Fatalf("insert/import output unexpected:\n%s", afterIns)
	}

	// Delete the inserted finial cleanly.
	out.Reset()
	errBuf.Reset()
	code = Edit([]string{path, "--delete", "post/finial", "--write", "--json"}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("delete failed: code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	afterDelBytes, _ := os.ReadFile(path)
	if strings.Contains(string(afterDelBytes), "finial") || !strings.Contains(string(afterDelBytes), "// Inner shape comment") {
		t.Fatalf("delete output unexpected:\n%s", string(afterDelBytes))
	}
}
