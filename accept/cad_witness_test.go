package accept_test

import (
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/greenware/accept"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/lang"
)

func compileGW(t *testing.T, src string) []byte {
	t.Helper()
	tree := lang.Parse([]byte("greenware 1\n" + src))
	f, pdiags := ast.Lower(tree)
	if diag.HasErrors(pdiags) {
		t.Fatalf("parse failed: %v", pdiags)
	}
	res, cdiags := compiler.Build(f, "main")
	if diag.HasErrors(cdiags) || res == nil || len(res.Outputs) == 0 || len(res.Outputs[0].Files) == 0 {
		t.Fatalf("compile failed: %v", cdiags)
	}
	return res.Outputs[0].Files[0].GLB
}

func evalAccept(t *testing.T, acceptBody string, glb []byte) *accept.Report {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cad.accept.gw")
	full := "greenware 1\naccept cad {\n" + acceptBody + "\n}\n"
	if err := os.WriteFile(p, []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, ds, err := accept.EvaluateGLBBytes(p, glb, "main", 0)
	if err != nil {
		t.Fatalf("EvaluateGLBBytes failed: %v (diags=%v)", err, ds)
	}
	return rep
}

func TestP12CADWitnessAssertions(t *testing.T) {
	src := `
asset cad_test {
  root = root
  length = m
  angle = deg
  up = +y
  forward = -z
}
material steel = pbr {
  base = #8899aa
  roughness = 0.4
  metallic = 0.8
}
part root {
  material = steel
  part plate {
    export = on
    box {
      at = (0, 0.01m, 0)
      size = (0.2m, 0.02m, 0.2m)
    }
  }
  part block_a {
    export = on
    box {
      at = (-0.05m, 0.06m, 0)
      size = (0.04m, 0.04m, 0.04m)
    }
  }
  part block_b {
    export = on
    box {
      at = (0.05m, 0.06m, 0)
      size = (0.04m, 0.04m, 0.04m)
    }
  }
  part outer_shell {
    export = on
    box {
      at = (0, 0.15m, 0)
      size = (0.08m, 0.08m, 0.08m)
    }
  }
  part inner_core {
    export = on
    box {
      at = (0, 0.15m, 0)
      size = (0.02m, 0.02m, 0.02m)
    }
  }
  socket mount_a {
    kind = mount
    at = (0, 0.02m, 0)
  }
  socket mount_b {
    kind = mount
    at = (0, 0.02m, 0.01m)
  }
  part rot_holder {
    export = on
    rot = (0deg, 90deg, 0deg)
    socket mount_rot {
      kind = mount
      at = (0, 0.02m, 0)
    }
  }
}
output main {
  file = "main.glb"
}
`
	glb := compileGW(t, src)

	acceptPass := `
outputs = [main]
lods = all
expect (clearance(block_a, block_b) > 0.059m && clearance(block_a, block_b) < 0.061m, "separated blocks have 60mm clearance")
expect (!interference(block_a, block_b), "separated blocks do not interfere")
expect (interference(outer_shell, inner_core), "enclosed core interferes with enclosing shell")
expect (clearance(outer_shell, inner_core) < 0m, "enclosed core has negative clearance")
expect (min_wall_thickness(plate) > 0.019m && min_wall_thickness(plate) < 0.021m, "plate thickness is 20mm")
expect (overhang_area(45deg, plate) == 0, "grounded plate has zero overhang")
expect (socket_aligned(mount_a, mount_b, 1deg), "parallel sockets align")
expect (com_margin(plate) > 0.09m, "centered plate COM lies safely inside support hull")
`
	rep := evalAccept(t, acceptPass, glb)
	if rep.Totals.Fail != 0 || rep.Totals.Refused != 0 || rep.Totals.Pass != 8 {
		for _, lv := range rep.Levels {
			for _, ex := range lv.Expects {
				t.Logf("verdict=%s msg=%q detail=%q measures=%+v", ex.Verdict, ex.Message, ex.Detail, ex.Measures)
			}
		}
		t.Fatalf("expected 8/8 CAD witness passes, got %+v", rep.Totals)
	}

	// Verify socket_aligned detects genuine 3D orientation mismatch (90deg Y rotation) on GLB socket nodes.
	doc, err := gltf.Decode(glb)
	if err != nil {
		t.Fatal(err)
	}
	for i := range doc.Nodes {
		if doc.Nodes[i].Name == "socket.mount_rot" {
			doc.Nodes[i].Rotation = &[4]float32{0, 0.70710678, 0, 0.70710678} // 90deg about +Y
		}
	}
	rotGLB, err := gltf.Encode(doc)
	if err != nil {
		t.Fatal(err)
	}
	repRot := evalAccept(t, `
outputs = [main]
lods = all
expect (!socket_aligned(mount_a, mount_rot, 5deg), "90deg rotated socket fails alignment")
`, rotGLB)
	if repRot.Totals.Pass != 1 {
		t.Fatalf("expected rotated socket test to pass, got %+v", repRot.Totals)
	}

	foundWitness := false
	for _, lv := range rep.Levels {
		for _, ex := range lv.Expects {
			for _, m := range ex.Measures {
				if m.Name == "clearance(block_a, block_b) witness_a" {
					foundWitness = true
				}
			}
		}
	}
	if !foundWitness {
		t.Fatal("expected witness_a coordinate measure on clearance assertion")
	}

	shelfSrc := `
asset shelf_test {
  root = bracket
  length = m
  angle = deg
  up = +y
  forward = -z
}
material steel = pbr {
  base = #8899aa
  roughness = 0.4
  metallic = 0.8
}
part bracket {
  material = steel
  box {
    at = (0, 0.01m, 0)
    size = (0.04m, 0.02m, 0.04m)
  }
  box {
    at = (0.04m, 0.07m, 0)
    size = (0.06m, 0.02m, 0.04m)
  }
}
output main {
  file = "shelf.glb"
}
`
	shelfGLB := compileGW(t, shelfSrc)
	acceptOverhang := `
outputs = [main]
lods = all
expect (overhang_area(45deg, bracket) > 0.002, "suspended shelf registers downward overhang area")
`
	repOv := evalAccept(t, acceptOverhang, shelfGLB)
	if repOv.Totals.Pass != 1 {
		for _, lv := range repOv.Levels {
			for _, ex := range lv.Expects {
				t.Logf("verdict=%s msg=%q detail=%q measures=%+v", ex.Verdict, ex.Message, ex.Detail, ex.Measures)
			}
		}
		t.Fatalf("expected overhang test pass, got %+v", repOv.Totals)
	}
}

func TestPass3EmptyProductSetRefusedAndTypedWitnesses(t *testing.T) {
	// EvaluateGLBSetWithText MUST NEVER pass an empty product set (even with outputs = all).
	dir := t.TempDir()
	accPath := filepath.Join(dir, "empty.accept.gw")
	accText := []byte(`greenware 1
accept empty_check {
  outputs = all
  expect (bounds().min.y >= 0m, "floor")
}
`)
	_, code, err := accept.EvaluateGLBSetWithText(accPath, accText, accept.Inputs{}, "")
	if err == nil || code == accept.ExitPass {
		t.Fatalf("expected EvaluateGLBSetWithText to fail on empty product set, got code=%d err=%v", code, err)
	}

	// Verify typed Witness metadata + stable Expectation IDs on clearance checks!
	src := `asset wpair { root = root length = m }
material steel = pbr { base = #8899aa roughness = 0.4 metallic = 0.7 }
part root {
  material = steel
  part a {
    export = on
    box { size = (0.04m, 0.04m, 0.04m) at = (-0.02m, 0.02m, 0m) }
  }
  part b {
    export = on
    box { size = (0.04m, 0.04m, 0.04m) at = (0.025m, 0.02m, 0m) }
  }
}
output main { file = "wpair.glb" }
`
	glb := compileGW(t, src)
	rep := evalAccept(t, `expect (clearance(a, b) >= 3mm, "clearance >= 3mm")`, glb)
	if rep.Totals.Pass != 1 || len(rep.Levels) != 1 || len(rep.Levels[0].Expects) != 1 {
		t.Fatalf("expected 1 passing expect, got %+v", rep.Totals)
	}
	ex := rep.Levels[0].Expects[0]
	if ex.ID == "" || ex.Witness == nil || !ex.Witness.Valid || ex.Witness.Kind != "clearance" {
		t.Fatalf("expected populated stable ID and typed clearance Witness, got id=%q witness=%+v", ex.ID, ex.Witness)
	}
	if ex.Witness.PointA == nil || ex.Witness.PointB == nil || ex.Witness.Threshold == nil || ex.Witness.Margin == nil {
		t.Fatalf("expected PointA, PointB, Threshold, Margin on Witness, got %+v", ex.Witness)
	}
	if rep.Levels[0].Block != "cad" {
		t.Fatalf("expected LevelReport.Block = cad, got %q", rep.Levels[0].Block)
	}
}
