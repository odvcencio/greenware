package recall

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/corkscrewdb"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/lang"
)

func TestCorkScrewDB3DDesignMemoryEndToEnd(t *testing.T) {
	dbDir := filepath.Join(t.TempDir(), "design-memory.csdb")
	st, err := Open(dbDir, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// 1. Index Greenware's full registry schema + shipped std/ libraries.
	regN, err := st.IndexRegistry()
	if err != nil || regN < 20 {
		t.Fatalf("IndexRegistry: n=%d err=%v", regN, err)
	}
	stdN, err := st.IndexStd()
	if err != nil || stdN < 12 {
		t.Fatalf("IndexStd: n=%d err=%v", stdN, err)
	}

	// 2. Index real workspace examples (bracket + goalpost) with compilation + 64D fingerprinting!
	bracketDir := filepath.Join("..", "examples", "bracket")
	wsStats, err := st.IndexWorkspace(bracketDir, true)
	if err != nil {
		t.Fatalf("IndexWorkspace(bracket): %v", err)
	}
	if wsStats.ComponentsIndexed == 0 || wsStats.ShapesIndexed == 0 {
		t.Fatalf("expected components & shapes from examples/bracket, got %+v", wsStats)
	}

	// Also index dist/field-beacon GLBs into the 64D geometric index for similarity contrast.
	beaconDir := filepath.Join("..", "dist", "field-beacon")
	if _, err := os.Stat(beaconDir); err == nil {
		bStats, err := st.IndexWorkspace(beaconDir, false)
		if err != nil {
			t.Fatalf("IndexWorkspace(field-beacon): %v", err)
		}
		if bStats.ShapesIndexed == 0 {
			t.Fatalf("expected beacon GLBs in shape index")
		}
	}

	// 3. Test Hybrid Dense + native code-aware BM25F recall with roaring-bitset filters!
	hits, err := st.Search("bearing_boss smooth_union torus collar", 5,
		corkscrewdb.Filter("kind", "template"),
		corkscrewdb.Filter("source", "std"),
	)
	if err != nil {
		t.Fatalf("Search templates: %v", err)
	}
	if len(hits) == 0 {
		t.Fatalf("expected std template hits")
	}
	foundBearing := false
	for _, h := range hits {
		if h.Metadata["kind"] != "template" || h.Metadata["source"] != "std" {
			t.Fatalf("roaring filter leaked non-matching entry: %+v", h.Metadata)
		}
		if strings.Contains(h.ID, "bearing_boss") {
			foundBearing = true
		}
	}
	if !foundBearing {
		t.Fatalf("expected bearing_boss in top 5 std templates, got: %+v", hits)
	}

	// 4. Test 64D geometric similarity recall directly on compiled bracket GLB!
	bracketSrc, err := os.ReadFile(filepath.Join(bracketDir, "bracket.gw"))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := ast.Lower(lang.Parse(bracketSrc))
	prod, _, _ := compiler.BuildWith(f, "", compiler.Options{})
	if prod == nil {
		t.Fatal("failed to compile bracket.gw")
	}
	bracketGLB := prod.Outputs[0].Files[0].GLB
	shapeHits, err := st.SimilarToGLB(bracketGLB, 3, corkscrewdb.Filter("watertight", "true"))
	if err != nil {
		t.Fatalf("SimilarToGLB: %v", err)
	}
	if len(shapeHits) == 0 {
		t.Fatalf("expected geometric shape hits")
	}
	if !strings.Contains(shapeHits[0].ID, "bracket.gw") {
		t.Fatalf("expected bracket.gw to be nearest geometric neighbor (top-1), got %s (score=%.4f)", shapeHits[0].ID, shapeHits[0].Score)
	}
	if shapeHits[0].Score < 0.95 {
		t.Fatalf("expected self-similarity > 0.95, got %.4f", shapeHits[0].Score)
	}

	// 5. Test HLC-versioned design trajectories + At(lamportClock) time-travel!
	clk1, err := st.RecordIteration(IterationRecord{
		AssetID:        "mount_bracket",
		Path:           "examples/bracket/bracket.gw",
		Summary:        "initial draft with rib dipping below floor",
		Source:         "extrude rib { at = (0, 0, 0) }",
		AcceptPassed:   5,
		AcceptFailed:   1,
		FailureSummary: "bounds().min.y = -0.05m failed floor clearance",
		Watertight:     true,
		Triangles:      4008,
	})
	if err != nil || clk1 == 0 {
		t.Fatalf("RecordIteration 1: clk=%d err=%v", clk1, err)
	}
	clk2, err := st.RecordIteration(IterationRecord{
		AssetID:      "mount_bracket",
		Path:         "examples/bracket/bracket.gw",
		Summary:      "added rest_on = thickness so gusset ribs sit flush on plate",
		Source:       "extrude rib { rest_on = thickness }",
		AcceptPassed: 8,
		AcceptFailed: 0,
		Watertight:   true,
		Triangles:    4008,
	})
	if err != nil || clk2 <= clk1 {
		t.Fatalf("RecordIteration 2: clk2=%d (clk1=%d) err=%v", clk2, clk1, err)
	}
	hist, err := st.History("mount_bracket")
	if err != nil || len(hist) != 2 {
		t.Fatalf("History: len=%d err=%v", len(hist), err)
	}
	// Time-travel to clk1: must see the failed floor-clearance draft, NOT the pass fix!
	at1, err := st.SearchTrajectoriesAt(clk1, "rib floor clearance", 3)
	if err != nil || len(at1) == 0 {
		t.Fatalf("SearchTrajectoriesAt(clk1): hits=%d err=%v", len(at1), err)
	}
	if at1[0].Metadata["accept_status"] != "fail" {
		t.Fatalf("expected accept_status=fail at clk1, got %q", at1[0].Metadata["accept_status"])
	}
	// At clk2 (latest): must see the passing rest_on version!
	at2, err := st.SearchTrajectoriesAt(clk2, "rest_on gusset ribs", 3)
	if err != nil || len(at2) == 0 {
		t.Fatalf("SearchTrajectoriesAt(clk2): hits=%d err=%v", len(at2), err)
	}
	if at2[0].Metadata["accept_status"] != "pass" {
		t.Fatalf("expected accept_status=pass at clk2, got %q", at2[0].Metadata["accept_status"])
	}

	// 6. Test GreenwareContextProvider compact <|gw_ctx|> formatting with hard filters.
	prov, err := NewGreenwareContextProvider(st, 4, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ctxText, ctxHits, err := prov.RetrieveContext(context.Background(), ContextRequest{
		Task:              "build a watertight mounting bracket with torus collar and sdf boss",
		RequireWatertight: true,
		RequireAcceptPass: true,
	})
	if err != nil {
		t.Fatalf("RetrieveContext: %v", err)
	}
	if !strings.HasPrefix(ctxText, "<|gw_ctx|>") || !strings.HasSuffix(strings.TrimSpace(ctxText), "<|/gw_ctx|>") || len(ctxHits) == 0 {
		t.Fatalf("unexpected context block (%d hits):\n%s", len(ctxHits), ctxText)
	}

	// 7. Close & reopen to prove WAL durability + recompute cold tier persistence!
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st2, err := Open(dbDir, Options{})
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer st2.Close()
	reopenHits, err := st2.Search("gusset_bracket", 3, corkscrewdb.Filter("source", "std"))
	if err != nil || len(reopenHits) == 0 {
		t.Fatalf("reopened search failed: hits=%d err=%v", len(reopenHits), err)
	}
	reopenShapes, err := st2.SimilarToGLB(bracketGLB, 2)
	if err != nil || len(reopenShapes) == 0 {
		t.Fatalf("reopened shape similarity failed: hits=%d err=%v", len(reopenShapes), err)
	}
}

// TestHonestAcceptanceVerificationP04 verifies P0.4:
// - Closed asset with a deliberately failing .accept.gw is NEVER returned by RequireAcceptPass.
// - Closed asset with NO .accept.gw stays "unchecked" and is NOT returned by RequireAcceptPass.
// - Assembly-level pass does NOT mark individual parts or std templates as accept_status=pass.
func TestHonestAcceptanceVerificationP04(t *testing.T) {
	wsDir := t.TempDir()
	boxGW := `greenware 1
asset test_cube {
  title = "Test cube"
  root = root
  length = m
  angle = deg
  up = y
  forward = -z
}
material m = pbr { base = #888888 roughness = 0.5 metallic = 0 }
part root {
  material = m
  box body { size = (1m, 1m, 1m) at = (0, 0.5m, 0) }
}
output main { file = "test_cube.glb" }
`
	if err := os.WriteFile(filepath.Join(wsDir, "failing.gw"), []byte(boxGW), 0o644); err != nil {
		t.Fatal(err)
	}
	failAcc := `greenware 1
accept failing {
  of = "failing.gw"
  outputs = [main]
  lods = all
  expect (bounds().size.x >= 5m, "impossible width")
}
`
	if err := os.WriteFile(filepath.Join(wsDir, "failing.accept.gw"), []byte(failAcc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "unchecked.gw"), []byte(boxGW), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "passing.gw"), []byte(boxGW), 0o644); err != nil {
		t.Fatal(err)
	}
	passAcc := `greenware 1
accept passing {
  of = "passing.gw"
  outputs = [main]
  lods = all
  expect (watertight(), "solid must be closed")
}
`
	if err := os.WriteFile(filepath.Join(wsDir, "passing.accept.gw"), []byte(passAcc), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := Open(filepath.Join(t.TempDir(), "p04.csdb"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.IndexStd(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.IndexWorkspace(wsDir, true); err != nil {
		t.Fatal(err)
	}

	prov, err := NewGreenwareContextProvider(st, 10, 4096)
	if err != nil {
		t.Fatal(err)
	}
	_, hits, err := prov.RetrieveContext(context.Background(), ContextRequest{
		Task:              "test_cube box root body",
		RequireWatertight: true,
		RequireAcceptPass: true,
		TopK:              10,
	})
	if err != nil {
		t.Fatal(err)
	}
	seenPassing := false
	for _, h := range hits {
		if strings.Contains(h.ID, "failing.gw") {
			t.Fatalf("failing contract asset leaked into RequireAcceptPass: %+v", h)
		}
		if strings.Contains(h.ID, "unchecked.gw") {
			t.Fatalf("unchecked asset leaked into RequireAcceptPass: %+v", h)
		}
		if strings.HasPrefix(h.ID, "part/") || strings.HasPrefix(h.ID, "std/") {
			t.Fatalf("unverified part/std record leaked into RequireAcceptPass: %+v", h)
		}
		if strings.HasPrefix(h.ID, "file/") && strings.HasSuffix(h.ID, "/passing.gw") {
			seenPassing = true
		}
	}
	if !seenPassing {
		t.Fatalf("expected verified file/passing.gw in RequireAcceptPass results, got %+v", hits)
	}
}
