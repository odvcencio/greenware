package tools

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/greenware/accept"
	"m31labs.dev/greenware/compiler"
)

const multiOutputClearanceGW = `greenware 1

// Unrelated top comment that MUST survive byte-for-byte intact.
asset dual_clamp {
  root = clamp
  length = m
}

param gap : length = 0.001m in 0.000m..0.012m

material alloy = pbr {
  base = #6a7688
  roughness = 0.35
  metallic = 0.80
}

lod 1 {
  max_error = 0.004m
  distance = 8m
}

part clamp {
  material = alloy
  part left_jaw {
    export = on
    box {
      size = (0.04m, 0.04m, 0.04m)
      at = (-0.02m, 0.02m, 0m)
    }
  }
  part right_jaw {
    export = on
    box {
      size = (0.04m, 0.04m, 0.04m)
      at = (0.02m + gap, 0.02m, 0m)
    }
  }
}

output main {
  file = "clamp-main.glb"
}

output alt {
  file = "clamp-alt.glb"
}
`

const multiOutputClearanceAccept = `greenware 1

accept dual_clamp_fit {
  outputs = all
  expect (clearance(left_jaw, right_jaw) >= 3mm, "jaw clearance at least 3mm")
  expect (bounds().min.y >= -0.5mm, "clamp rests on floor")
}
`

func TestWitnessGuidedParametricRepairMultiOutputLOD(t *testing.T) {
	dir := t.TempDir()
	gwPath := filepath.Join(dir, "clamp.gw")
	accPath := filepath.Join(dir, "clamp.accept.gw")
	if err := os.WriteFile(gwPath, []byte(multiOutputClearanceGW), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(accPath, []byte(multiOutputClearanceAccept), 0o644); err != nil {
		t.Fatal(err)
	}

	step := 0.001 // 1mm grid steps
	coldProp, err := ProposeParametricRepair(RepairRequest{
		SourcePath: gwPath,
		AcceptPath: accPath,
		Params:     []RepairParamSpec{{Name: "gap", Step: step}},
	})
	if err != nil {
		t.Fatalf("ProposeParametricRepair cold: %v", err)
	}
	if coldProp.Status != "found" {
		t.Fatalf("expected status=found, got %s (%s)", coldProp.Status, coldProp.Reason)
	}
	if coldProp.ParamName != "gap" {
		t.Fatalf("expected param gap, got %q", coldProp.ParamName)
	}
	// Smallest edit moving gap from 1mm to >=3mm on 1mm step grid is exactly 3mm (delta +2mm).
	if coldProp.NewValue < 0.00299 || coldProp.NewValue > 0.00301 {
		t.Fatalf("expected smallest repair gap=0.003m, got %.6fm", coldProp.NewValue)
	}
	// All 4 cells (2 outputs x 2 LODs) must be accounted for and passing!
	if len(coldProp.ProductMatrix) != 4 {
		t.Fatalf("expected 4 (output, LOD) cells, got %d: %+v", len(coldProp.ProductMatrix), coldProp.ProductMatrix)
	}
	for _, cell := range coldProp.ProductMatrix {
		if cell.Problem != "" || cell.Failed > 0 || cell.Refused > 0 || cell.Unavailable > 0 || cell.Passed != 2 {
			t.Fatalf("expected every cell to pass 2/2 cleanly, got %+v", cell)
		}
		if cell.GLBSHA256 == "" || cell.FIRSHA256 == "" {
			t.Fatalf("expected non-empty GLB/FIR hashes on cell %+v", cell)
		}
	}
	// Witness points & measurements before/after must be populated.
	if coldProp.BeforeWitness == nil || coldProp.AfterWitness == nil {
		t.Fatalf("expected BeforeWitness and AfterWitness, got before=%v after=%v", coldProp.BeforeWitness, coldProp.AfterWitness)
	}
	if coldProp.BeforeWitness.PointA == nil || coldProp.BeforeWitness.PointB == nil || coldProp.AfterWitness.PointA == nil || coldProp.AfterWitness.PointB == nil {
		t.Fatalf("expected 3D witness points on before & after clearance witnesses")
	}
	if coldProp.BeforeWitness.Measured >= 0.003 || coldProp.AfterWitness.Measured < 0.00299 {
		t.Fatalf("unexpected before/after clearance: %.6f -> %.6f", coldProp.BeforeWitness.Measured, coldProp.AfterWitness.Measured)
	}
	// Unrelated bytes must be 100% preserved!
	if !strings.Contains(string(coldProp.CandidateSource), "// Unrelated top comment that MUST survive byte-for-byte intact.") {
		t.Fatalf("unrelated comment was lost in candidate source")
	}
	// Disk must remain untouched (read-only preview)!
	diskNow, _ := os.ReadFile(gwPath)
	if !bytes.Equal(diskNow, []byte(multiOutputClearanceGW)) {
		t.Fatalf("ProposeParametricRepair modified source file on disk!")
	}

	// Warm MeshCache run MUST produce bit-identical proposal, diff, and GLB hashes!
	cache := compiler.NewMeshCache(64)
	warmProp, err := ProposeParametricRepair(RepairRequest{
		SourcePath: gwPath,
		AcceptPath: accPath,
		Params:     []RepairParamSpec{{Name: "gap", Step: step}},
		Cache:      cache,
	})
	if err != nil {
		t.Fatalf("ProposeParametricRepair warm: %v", err)
	}
	if warmProp.CandidateSourceSHA != coldProp.CandidateSourceSHA || warmProp.Diff != coldProp.Diff {
		t.Fatalf("cold vs warm mismatch: coldSHA=%s warmSHA=%s", coldProp.CandidateSourceSHA, warmProp.CandidateSourceSHA)
	}
	for i := range coldProp.ProductMatrix {
		if warmProp.ProductMatrix[i].GLBSHA256 != coldProp.ProductMatrix[i].GLBSHA256 {
			t.Fatalf("cell %d GLB hash drift between cold and warm build", i)
		}
	}
}

func TestWitnessGuidedParametricRepairRejectsRegressionAndRefusesInvalid(t *testing.T) {
	dir := t.TempDir()
	gwPath := filepath.Join(dir, "clamp.gw")
	accPath := filepath.Join(dir, "clamp.accept.gw")
	if err := os.WriteFile(gwPath, []byte(multiOutputClearanceGW), 0o644); err != nil {
		t.Fatal(err)
	}
	// Add a tight max-X cap (0.0415m) that PASSES initially (right_jaw max.x = 0.041m)
	// but BREAKS whenever gap >= 2mm! Thus fixing clearance MUST be rejected for regression!
	regAccept := `greenware 1

accept dual_clamp_conflict {
  outputs = all
  expect (clearance(left_jaw, right_jaw) >= 3mm, "jaw clearance at least 3mm")
  expect (bounds().max.x <= 0.0415m, "clamp fits inside 41.5mm envelope")
}
`
	if err := os.WriteFile(accPath, []byte(regAccept), 0o644); err != nil {
		t.Fatal(err)
	}
	prop, err := ProposeParametricRepair(RepairRequest{
		SourcePath: gwPath,
		AcceptPath: accPath,
		Params:     []RepairParamSpec{{Name: "gap", Step: 0.001}},
	})
	if err != nil {
		t.Fatalf("ProposeParametricRepair: %v", err)
	}
	if prop.Status != "no_candidate_within_bounds" {
		t.Fatalf("expected regression candidates to be rejected (no_candidate_within_bounds), got %s (newVal=%.4f)", prop.Status, prop.NewValue)
	}
	if prop.RejectedRegressions == 0 {
		t.Fatalf("expected RejectedRegressions > 0, got 0")
	}

	// Missing node in acceptance contract MUST produce an explicit refusal!
	refuseAcc := filepath.Join(dir, "missing.accept.gw")
	if err := os.WriteFile(refuseAcc, []byte(`greenware 1
accept bad {
  expect (clearance(left_jaw, nonexistent_part) >= 3mm, "missing part")
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	refProp, err := ProposeParametricRepair(RepairRequest{
		SourcePath: gwPath,
		AcceptPath: refuseAcc,
		Params:     []RepairParamSpec{{Name: "gap", Step: 0.001}},
	})
	if err != nil {
		t.Fatalf("ProposeParametricRepair refused: %v", err)
	}
	if refProp.Status != "refused" {
		t.Fatalf("expected status=refused for missing geometry, got %s", refProp.Status)
	}
}

func TestWitnessGuidedParametricRepairConflictOnDrift(t *testing.T) {
	dir := t.TempDir()
	// Include a local imported template library so we can verify dependency-only drift!
	depPath := filepath.Join(dir, "jawlib.gw")
	if err := os.WriteFile(depPath, []byte(`greenware 1
asset jawlib { root = j length = m }
part j {}
template jaw_block(x: length = 0m) {
  box {
    size = (0.04m, 0.04m, 0.04m)
    at = (x, 0.02m, 0m)
  }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `greenware 1
asset dep_clamp { root = clamp length = m }
import "jawlib.gw" as j
param gap : length = 0.001m in 0.000m..0.010m
material alloy = pbr { base = #8899aa roughness = 0.4 metallic = 0.5 }
part clamp {
  material = alloy
  part a {
    export = on
    box { size = (0.04m, 0.04m, 0.04m) at = (-0.02m, 0.02m, 0m) }
  }
  part b {
    export = on
    box { size = (0.04m, 0.04m, 0.04m) at = (0.02m + gap, 0.02m, 0m) }
  }
}
output main { file = "dep.glb" }
`
	acc := `greenware 1
accept dep_fit {
  expect (clearance(a, b) >= 3mm, "clearance >= 3mm")
}
`
	gwPath := filepath.Join(dir, "dep_clamp.gw")
	accPath := filepath.Join(dir, "dep_clamp.accept.gw")
	_ = os.WriteFile(gwPath, []byte(src), 0o644)
	_ = os.WriteFile(accPath, []byte(acc), 0o644)

	prop, err := ProposeParametricRepair(RepairRequest{
		SourcePath: gwPath,
		AcceptPath: accPath,
		ProjectDir: dir,
		Params:     []RepairParamSpec{{Name: "gap", Step: 0.001}},
	})
	if err != nil || prop.Status != "found" {
		t.Fatalf("expected found proposal, got status=%+v err=%v", prop, err)
	}

	// Mutate ONLY the imported dependency file between preview and apply!
	if err := os.WriteFile(depPath, []byte(`greenware 1
asset jawlib { root = j length = m }
part j {}
template jaw_block(x: length = 0m) {
  box {
    size = (0.042m, 0.04m, 0.04m)
    at = (x, 0.02m, 0m)
  }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = VerifyAndApplyRepairFile(gwPath, accPath, dir, prop.BaseSourceSHA, prop.AcceptSHA, prop.DependencyDigest, prop.CandidateSource)
	if _, isConf := IsConflict(err); !isConf {
		t.Fatalf("expected ConflictError after dependency-only edit, got %v", err)
	}
	// Disk source MUST remain untouched after conflict!
	diskNow, _ := os.ReadFile(gwPath)
	if string(diskNow) != src {
		t.Fatalf("source was modified despite dependency conflict!")
	}
}

func TestPass3EditExprAffineAdditionAndCanonicalTarget(t *testing.T) {
	// Pass 3 High: `at = anchor + (1m, 0m, 0m)` moving X from 11m to 12m must
	// add +1m to the offset -> `(2m, 0m, 0m)`, NOT write `12m`!
	src := []byte(`greenware 1
let anchor = (10m, 0m, 0m)
asset move_test { length = m }
part root {
  box b {
    size = (1m, 1m, 1m)
    at = anchor + (1m, 0m, 0m)
  }
}
output main { file = "m.glb" }
`)
	start := bytes.Index(src, []byte("box b {"))
	end := bytes.Index(src[start:], []byte("}")) + start + 1
	out, _, err := ApplyVec3Delta(src, "root/b", start, end, "at", [3]float64{11, 0, 0}, [3]float64{12, 0, 0}, "m")
	if err != nil {
		t.Fatalf("ApplyVec3Delta: %v", err)
	}
	if !strings.Contains(string(out), "at = anchor + (2m, 0m, 0m)") {
		t.Fatalf("expected `at = anchor + (2m, 0m, 0m)`, got:\n%s", string(out))
	}

	// Pass 3 High: CanonicalTarget must resolve symlinked ancestors and dangling symlinks!
	tmp := t.TempDir()
	outside := t.TempDir()
	linkDir := filepath.Join(tmp, "linked_sub")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	nestedNonExistent := filepath.Join(linkDir, "deep", "new", "out.gw")
	canon, err := CanonicalTarget(nestedNonExistent)
	if err != nil {
		t.Fatalf("CanonicalTarget nested: %v", err)
	}
	outsideCanon, _ := filepath.EvalSymlinks(outside)
	if !strings.HasPrefix(canon, outsideCanon+string(filepath.Separator)) {
		t.Fatalf("expected CanonicalTarget to resolve through symlinked ancestor into %s, got %s", outsideCanon, canon)
	}
	dangling := filepath.Join(tmp, "dangling.gw")
	if err := os.Symlink(filepath.Join(outside, "escaped.gw"), dangling); err != nil {
		t.Fatal(err)
	}
	canonDangling, err := CanonicalTarget(dangling)
	if err != nil {
		t.Fatalf("CanonicalTarget dangling: %v", err)
	}
	if !strings.HasPrefix(canonDangling, outsideCanon+string(filepath.Separator)) {
		t.Fatalf("expected CanonicalTarget to resolve dangling symlink into %s, got %s", outsideCanon, canonDangling)
	}
	_ = accept.Pass
}
