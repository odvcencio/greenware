package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDiffGLBAndFingerprintCommands(t *testing.T) {
	amber := filepath.Join("..", "dist", "field-beacon", "amber.glb")
	mint := filepath.Join("..", "dist", "field-beacon", "mint.glb")
	if _, err := os.Stat(amber); err != nil {
		t.Skip("field-beacon fixtures absent:", err)
	}

	// Self-diff must report zero Hausdorff and zero visual pixel diff.
	var out, errBuf bytes.Buffer
	code := DiffGLBCommand([]string{amber, amber, "--width", "128", "--height", "128", "--json"}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("self diff-glb failed: %d %s", code, errBuf.String())
	}
	var selfRep GLBDiffReport
	if err := json.Unmarshal(out.Bytes(), &selfRep); err != nil {
		t.Fatalf("decode self diff: %v", err)
	}
	if selfRep.HausdorffM > 1e-9 || selfRep.VisualChangedPixels != 0 {
		t.Fatalf("self diff non-zero: hausdorff=%v px=%d", selfRep.HausdorffM, selfRep.VisualChangedPixels)
	}

	// Cross-diff with output PNG.
	diffPNG := filepath.Join(t.TempDir(), "diff.png")
	out.Reset()
	errBuf.Reset()
	code = DiffGLBCommand([]string{amber, mint, "--width", "128", "--height", "128", "--image", diffPNG, "--json"}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("cross diff-glb failed: %d %s", code, errBuf.String())
	}
	var crossRep GLBDiffReport
	if err := json.Unmarshal(out.Bytes(), &crossRep); err != nil {
		t.Fatalf("decode cross diff: %v", err)
	}
	if crossRep.HausdorffM <= 0.1 || crossRep.VisualChangedPixels == 0 {
		t.Fatalf("expected positive geometric and visual diff, got %+v", crossRep)
	}
	pngBytes, err := os.ReadFile(diffPNG)
	if err != nil || len(pngBytes) < 100 || string(pngBytes[:4]) != "\x89PNG" {
		t.Fatalf("diff PNG invalid: err=%v len=%d", err, len(pngBytes))
	}

	// Fingerprint JSON command.
	out.Reset()
	errBuf.Reset()
	code = FingerprintCommand([]string{amber, "--json"}, &out, &errBuf)
	if code != ExitOK {
		t.Fatalf("fingerprint failed: %d %s", code, errBuf.String())
	}
	var fpRep FingerprintReport
	if err := json.Unmarshal(out.Bytes(), &fpRep); err != nil {
		t.Fatalf("decode fingerprint: %v", err)
	}
	if !fpRep.Manufacturable.Watertight || fpRep.Fingerprint.Triangles == 0 {
		t.Fatalf("unexpected fingerprint report: %+v", fpRep)
	}
}
