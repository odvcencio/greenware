package accept

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStandaloneGLBPassAndFailSheet(t *testing.T) {
	glbPath := filepath.Join("..", "dist", "field-beacon", "amber.glb")
	if _, err := os.Stat(glbPath); err != nil {
		t.Skip("amber.glb fixture absent:", err)
	}
	dir := t.TempDir()

	// 1. Passing standalone accept check (no .gw source required).
	passAccept := filepath.Join(dir, "pass.accept.gw")
	passSrc := `greenware 1

accept beacon {
  outputs = [beacon]
  lods = all

  expect (triangles() <= 10000, "triangle budget")
  expect (bounds().max.y >= 0.5m, "minimum height")
  expect (bounds().max.y <= 2.0m, "maximum height")
}
`
	if err := os.WriteFile(passAccept, []byte(passSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := Command([]string{passAccept, "--glb", glbPath, "--output", "beacon", "--lod", "0", "--json"}, &out, &errBuf)
	if code != ExitPass {
		t.Fatalf("expected ExitPass (0), got %d; stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode json report: %v\n%s", err, out.String())
	}
	if rep.Totals.Pass != 3 || rep.Totals.Fail != 0 {
		t.Fatalf("unexpected totals: %+v", rep.Totals)
	}

	// 2. Failing standalone accept check with --fail-dir emits deterministic contact sheet PNG.
	failAccept := filepath.Join(dir, "fail.accept.gw")
	failSrc := `greenware 1

accept beacon {
  outputs = [beacon]
  lods = all

  expect (triangles() <= 100, "strict triangle cap")
}
`
	if err := os.WriteFile(failAccept, []byte(failSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	failDir := filepath.Join(dir, "fail-renders")
	out.Reset()
	errBuf.Reset()
	code = Command([]string{failAccept, "--glb", glbPath, "--output", "beacon", "--fail-dir", failDir, "--json"}, &out, &errBuf)
	if code != ExitFail {
		t.Fatalf("expected ExitFail (1), got %d; stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var frep Report
	if err := json.Unmarshal(out.Bytes(), &frep); err != nil {
		t.Fatalf("decode fail report: %v", err)
	}
	if len(frep.Levels) != 1 {
		t.Fatalf("unexpected level count: %+v", frep.Levels)
	}
	lvl := frep.Levels[0]
	if lvl.FailureImage == "" || lvl.FailureImageSHA == "" {
		t.Fatalf("expected failure_image and failure_image_sha256, got %+v", lvl)
	}
	pngBytes, err := os.ReadFile(lvl.FailureImage)
	if err != nil {
		t.Fatalf("read failure image %s: %v", lvl.FailureImage, err)
	}
	if len(pngBytes) < 100 || string(pngBytes[:4]) != "\x89PNG" {
		t.Fatalf("failure image is not a valid PNG (%d bytes)", len(pngBytes))
	}
}
