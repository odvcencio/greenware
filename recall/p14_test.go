package recall_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/recall"
)

func compileTestGLB(t *testing.T, src string) []byte {
	t.Helper()
	f, pds := ast.Lower(lang.Parse([]byte("greenware 1\n" + src)))
	if diag.HasErrors(pds) {
		t.Fatalf("parse failed: %v", pds)
	}
	prod, _, bds := compiler.BuildWith(f, "", compiler.Options{})
	if diag.HasErrors(bds) || prod == nil || len(prod.Outputs) == 0 || len(prod.Outputs[0].Files) == 0 {
		t.Fatalf("compile failed: %v", bds)
	}
	return prod.Outputs[0].Files[0].GLB
}

func TestP14MultiChannelAssemblyRelationsRepairsAndManifest(t *testing.T) {
	storeDir := t.TempDir()
	st, err := recall.Open(storeDir, recall.Options{})
	if err != nil {
		t.Fatalf("open recall store: %v", err)
	}
	defer st.Close()

	// 1. Engineering token preservation: signed dimensions (-0.5m vs +0.5m) & failure codes.
	svNeg := recall.SparseEncode("shift part by -0.5m fixing GW-ACCEPT")
	svPos := recall.SparseEncode("shift part by +0.5m fixing GW-ACCEPT")
	if svNeg == nil || svPos == nil || len(svNeg.Indices) == 0 {
		t.Fatal("expected non-empty SparseEncode vectors")
	}
	// Vectors for -0.5m and +0.5m must differ!
	same := len(svNeg.Indices) == len(svPos.Indices)
	if same {
		for i := range svNeg.Indices {
			if svNeg.Indices[i] != svPos.Indices[i] || svNeg.Values[i] != svPos.Values[i] {
				same = false
				break
			}
		}
	}
	if same {
		t.Fatal("SparseEncode failed to distinguish -0.5m from +0.5m")
	}

	// 2. Sortable fixed-point metric range filtering (signed + float).
	if !(recall.EncodeSortableMetric(-0.5) < recall.EncodeSortableMetric(0.0) &&
		recall.EncodeSortableMetric(0.0) < recall.EncodeSortableMetric(0.025) &&
		recall.EncodeSortableMetric(0.025) < recall.EncodeSortableMetric(1.5)) {
		t.Fatal("EncodeSortableMetric did not preserve numeric order")
	}

	// 3. Multi-vector assembly -> part winning-child retrieval!
	asmGLB := compileTestGLB(t, `
asset widget_asm { root = root length = m angle = deg up = +y forward = -z }
material m = pbr { base = #778899 roughness = 0.5 metallic = 0.2 }
part root {
  material = m
  part tall_pillar {
    export = on
    box { at = (0, 0.5m, 0) size = (0.08m, 1.0m, 0.08m) }
  }
  part flat_plate {
    export = on
    box { at = (0.5m, 0.01m, 0) size = (0.6m, 0.02m, 0.6m) }
  }
}
output main { file = "widget.glb" }
`)
	if err := st.IndexAssemblyParts("asm/widget", asmGLB, map[string]string{"source": "test"}); err != nil {
		t.Fatalf("IndexAssemblyParts failed: %v", err)
	}
	queryPillarGLB := compileTestGLB(t, `
asset query_pillar { root = p length = m angle = deg up = +y forward = -z }
material m = pbr { base = #778899 roughness = 0.5 metallic = 0.2 }
part p {
  material = m
  box { at = (0, 0.5m, 0) size = (0.08m, 1.0m, 0.08m) }
}
output main { file = "q.glb" }
`)
	matches, err := st.SearchAssembliesByPartGLB(queryPillarGLB, 3)
	if err != nil || len(matches) == 0 {
		t.Fatalf("SearchAssembliesByPartGLB failed: matches=%v err=%v", matches, err)
	}
	if matches[0].AssemblyID != "asm/widget" || matches[0].PartMetadata["part_name"] != "tall_pillar" {
		t.Fatalf("expected winning child tall_pillar in asm/widget, got %+v", matches[0])
	}

	// Verify exact IEEE-754 total ordering of EncodeSortableMetric across full range.
	vals := []float64{-1e9, -1.5, -1e-9, 0, 1e-9, 0.25, 100.0, 1e9}
	for i := 1; i < len(vals); i++ {
		a, b := recall.EncodeSortableMetric(vals[i-1]), recall.EncodeSortableMetric(vals[i])
		if !(a < b) {
			t.Fatalf("EncodeSortableMetric order broken: %v (%s) >= %v (%s)", vals[i-1], a, vals[i], b)
		}
	}

	// 4. Failure-to-repair retrieval & explicit relations.
	if err := st.RecordFailureRepair(recall.FailureRepairRecord{
		AssetID:        "bracket",
		Assertion:      "clearance(bolt, collar) > 0.002m",
		FailureCode:    "GW-ACCEPT",
		WitnessSummary: "bolt overlaps collar by -0.004m",
		OffendingParts: "bolt, collar",
		RepairSummary:  "offset bolt x by +0.006m preserving width expression",
		RepairPatch:    "x = width * 0.4 + 0.006m",
		VerifiedPass:   true,
	}); err != nil {
		t.Fatalf("RecordFailureRepair failed: %v", err)
	}
	repairs, err := st.SearchRepairs("bolt overlaps collar clearance GW-ACCEPT", "", true, 3)
	if err != nil || len(repairs) == 0 || repairs[0].ID == "" || !strings.Contains(repairs[0].RepairPatch, "+ 0.006m") {
		t.Fatalf("SearchRepairs failed: got %+v err=%v", repairs, err)
	}
	rels, err := st.QueryRelations("bracket", "fixed_by", "", 5)
	if err != nil || len(rels) == 0 {
		t.Fatalf("QueryRelations(bracket, fixed_by) failed: %+v err=%v", rels, err)
	}

	// 5. Completed-scan manifest + tombstone removal on deleted file!
	ws := t.TempDir()
	f1 := filepath.Join(ws, "a.gw")
	f2 := filepath.Join(ws, "b.gw")
	gwBody := "greenware 1\nasset a { root = r length = m angle = deg up = +y forward = -z }\nmaterial m = pbr { base = #888888 roughness = 0.5 metallic = 0.1 }\npart r { material = m box { size = (0.1m, 0.1m, 0.1m) } }\noutput main { file = \"a.glb\" }\n"
	if err := os.WriteFile(f1, []byte(gwBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte(strings.ReplaceAll(gwBody, "asset a", "asset b_vanish")), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.IndexWorkspace(ws, false); err != nil {
		t.Fatalf("IndexWorkspace 1 failed: %v", err)
	}
	// Delete b.gw and re-index -> b_vanish must be tombstoned!
	_ = os.Remove(f2)
	if _, err := st.IndexWorkspace(ws, false); err != nil {
		t.Fatalf("IndexWorkspace 2 failed: %v", err)
	}
	hits, err := st.Search("b_vanish", 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if strings.HasSuffix(h.ID, "/b.gw") {
			t.Fatalf("expected deleted b.gw to be tombstoned, still returned: %+v", h)
		}
	}

	// 6. RetrieveContext returns ONLY actually included hits & valid UTF-8 truncation!
	// Index a multi-byte UTF-8 file and query with tight MaxBytes.
	f3 := filepath.Join(ws, "utf8.gw")
	utf8Comment := "// 📐 " + strings.Repeat("héllo_世界_", 40) + "\n"
	if err := os.WriteFile(f3, []byte(utf8Comment+gwBody), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = st.IndexWorkspace(ws, false)
	prov, err := recall.NewGreenwareContextProvider(st, 5, 220)
	if err != nil {
		t.Fatal(err)
	}
	ctxText, included, err := prov.RetrieveContext(context.Background(), recall.ContextRequest{
		Task:     "héllo asset",
		TopK:     5,
		MaxBytes: 220,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(ctxText) {
		t.Fatal("RetrieveContext split a multi-byte UTF-8 rune!")
	}
	if len(included) > 1 {
		t.Fatalf("expected tight 220-byte budget to include <= 1 hit, returned %d", len(included))
	}
}
