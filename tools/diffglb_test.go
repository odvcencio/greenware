package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/greenware/kernel/geom"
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
	if selfRep.HausdorffM > 1e-9 || selfRep.VisualChangedPixels != 0 || selfRep.MeanNormalDeg > 1e-9 || selfRep.MaxNormalDeg > 1e-9 || selfRep.SilhouetteIoU != 1.0 {
		t.Fatalf("self diff non-zero: hausdorff=%v px=%d meanNrm=%.6f maxNrm=%.6f iou=%.6f",
			selfRep.HausdorffM, selfRep.VisualChangedPixels, selfRep.MeanNormalDeg, selfRep.MaxNormalDeg, selfRep.SilhouetteIoU)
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

func TestP12FoldedQuadInteriorSurfaceDiff(t *testing.T) {
	// Two meshes with IDENTICAL 4 vertices forming a folded saddle quad,
	// triangulated along alternate diagonals (0-2 vs 1-3).
	// Vertex-only diff falsely reports 0.0; interior sampling MUST report > 0!
	v0 := [3]float64{0, 0, 0}
	v1 := [3]float64{1, 0.5, 0}
	v2 := [3]float64{1, 0, 1}
	v3 := [3]float64{0, 0.5, 1}

	trisA := []geom.Tri{{v0, v1, v2}, {v0, v2, v3}}
	trisB := []geom.Tri{{v0, v1, v3}, {v1, v2, v3}}

	st := directedSurfaceStats(trisA, geom.NewBVH(trisB))
	if st.maxD < 0.2 {
		t.Fatalf("folded-quad alternate-diagonal interior diff = %.6f, want > 0.2 (must sample triangle interiors!)", st.maxD)
	}
	if st.maxAng < 10.0 {
		t.Fatalf("folded-quad alternate-diagonal max normal angle = %.2f deg, want > 10 deg", st.maxAng)
	}
}
