package compiler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/greenware/accept"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/render"
)

func TestUpgradedPrimitivesEndToEndCompilerAndAccept(t *testing.T) {
	src := `greenware 1

asset workshop_assembly {
  title = "Upgraded primitives showcase"
  root = assembly
  length = m
  angle = deg
  up = +y
  forward = -z
}

param scale_w : length = 0.40m in 0.2m..0.8m

material steel = pbr { base = #7b8794 roughness = 0.35 metallic = 0.85 }
material copper = pbr { base = #c87533 roughness = 0.28 metallic = 0.90 }
material ceramic = pbr { base = #e2ddd5 roughness = 0.45 metallic = 0.05 }

part assembly {
  material = steel

  // 1. Cone frustum resting cleanly on y = 0 via rest_on.
  cone pedestal {
    at = (-0.8m, 0m, 0m)
    rest_on = 0m
    radius = 0.16m
    top_radius = 0.10m
    height = 0.30m
    segments = 20
  }

  // 2. Capsule resting cleanly on y = 0 via rest_on.
  capsule column {
    at = (-0.4m, 0m, 0m)
    rest_on = 0m
    radius = 0.07m
    height = 0.42m
    segments = 20
  }

  // 3. Torus ring.
  torus collar {
    at = (0m, 0.22m, 0m)
    major_radius = 0.14m
    minor_radius = 0.035m
    major_segments = 24
    minor_segments = 12
    material = copper
  }

  // 4. Concave L-bracket extrusion.
  extrude bracket {
    at = (0.45m, 0m, 0m)
    rest_on = 0m
    depth = 0.18m
    point (0m, 0m)
    point (0.28m, 0m)
    point (0.28m, 0.09m)
    point (0.09m, 0.09m)
    point (0.09m, 0.28m)
    point (0m, 0.28m)
  }

  // 5. Subdivided box (smooth rounded cushion).
  box pillow {
    at = (0.95m, 0m, 0m)
    rest_on = 0m
    size = (0.24m, 0.18m, 0.24m)
    material = ceramic
    subdivide {
      levels = 2
      crease = 0deg
    }
  }

  // 6. Rational thickened NURBS dome canopy (closed watertight shell).
  nurbs_surface canopy {
    at = (0m, 0.55m, 0m)
    points_u = 3
    points_v = 3
    degree_u = 2
    degree_v = 2
    seg_u = 8
    seg_v = 8
    thickness = 0.02m
    material = ceramic
    point (-0.25m, 0m, -0.25m, 1)
    point (0m, 0.05m, -0.25m, 1)
    point (0.25m, 0m, -0.25m, 1)
    point (-0.25m, 0.05m, 0m, 1)
    point (0m, 0.18m, 0m, 1.5)
    point (0.25m, 0.05m, 0m, 1)
    point (-0.25m, 0m, 0.25m, 1)
    point (0m, 0.05m, 0.25m, 1)
    point (0.25m, 0m, 0.25m, 1)
  }

  // 7. Exact CSG boolean subtract (drilled block).
  boolean block_bore {
    at = (-0.4m, 0m, 0.45m)
    rest_on = 0m
    op = subtract
    box stock { size = (scale_w, 0.14m, 0.24m) }
    cylinder bore { radius = 0.05m height = 0.30m segments = 16 }
  }

  // 8. Smooth-blended SDF implicit solid with drilled bore.
  sdf organic_hub {
    at = (0.4m, 0m, 0.45m)
    rest_on = 0m
    op = subtract
    resolution = 20
    material = copper
    sdf body {
      op = smooth_union
      smooth = 0.04m
      box plate { size = (0.30m, 0.10m, 0.22m) }
      cylinder boss { at = (0m, 0.06m, 0m) radius = 0.08m height = 0.16m }
    }
    cylinder hole { at = (0m, 0.03m, 0m) radius = 0.035m height = 0.30m }
  }

  socket mount_center {
    kind = anchor
    at = (0m, 0m, 0m)
  }
}

output main {
  file = "assembly.glb"
}
`

	// Compile twice and assert byte-for-byte determinism!
	f1, ds1 := ast.Lower(lang.Parse([]byte(src)))
	if diag.HasErrors(ds1) {
		t.Fatalf("lower errors: %v", ds1)
	}
	p1, _, dsBuild1 := BuildWith(f1, "", Options{})
	if p1 == nil || diag.HasErrors(dsBuild1) {
		t.Fatalf("build 1 failed: %v", dsBuild1)
	}
	f2, _ := ast.Lower(lang.Parse([]byte(src)))
	p2, _, dsBuild2 := BuildWith(f2, "", Options{})
	if p2 == nil || diag.HasErrors(dsBuild2) {
		t.Fatalf("build 2 failed: %v", dsBuild2)
	}
	glb1 := p1.Outputs[0].Files[0].GLB
	glb2 := p2.Outputs[0].Files[0].GLB
	if !bytes.Equal(glb1, glb2) {
		t.Fatalf("compiled GLB differs between two identical runs (%d vs %d bytes)", len(glb1), len(glb2))
	}

	// Verify standalone accept with the new manufacturability builtins!
	dir := t.TempDir()
	glbPath := filepath.Join(dir, "assembly.glb")
	if err := os.WriteFile(glbPath, glb1, 0o644); err != nil {
		t.Fatal(err)
	}
	accPath := filepath.Join(dir, "assembly.accept.gw")
	accSrc := `greenware 1

accept assembly {
  outputs = [main]
  lods = all

  expect (bounds().min.y > -2mm, "everything rests on or above y = 0")
  expect (bounds().max.y > 0.55m, "canopy sits above hub")
  expect (triangles() > 500, "rich multi-primitive geometry")
  expect (surface_area() > 0.5, "non-trivial surface area")
  expect (volume() > 0.01, "positive enclosed volume")
  expect (non_manifold_edges() == 0, "clean manifold topology")
}
`
	if err := os.WriteFile(accPath, []byte(accSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := accept.Command([]string{accPath, "--glb", glbPath, "--output", "main", "--json"}, &out, &errBuf)
	if code != accept.ExitPass {
		t.Fatalf("accept failed code=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// Render a 2x2 contact sheet deterministically.
	res, err := render.RenderGLB(glb1, render.Options{
		Width: 256, Height: 256, View: render.ViewSheet, Mode: render.ModeShaded, ShowSockets: true,
	})
	if err != nil {
		t.Fatalf("render sheet failed: %v", err)
	}
	if res.CoveredPixels == 0 || len(res.PNG) < 200 {
		t.Fatalf("unexpected render output: covered=%d bytes=%d", res.CoveredPixels, len(res.PNG))
	}
}

func TestPinnedMeshImportAndLockFailure(t *testing.T) {
	amber, err := os.ReadFile(filepath.Join("..", "dist", "field-beacon", "amber.glb"))
	if err != nil {
		t.Skip("amber.glb absent:", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "greenware.mod"), []byte("module test/mesh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "part.glb"), amber, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(amber)
	goodHash := hex.EncodeToString(sum[:])

	makeSrc := func(h string) []byte {
		return []byte(fmt.Sprintf(`greenware 1

asset pinned {
  root = root
}

part root {
  mesh imported {
    file = "part.glb"
    sha256 = "%s"
    normalize_height = 1.5m
    center = on
  }
}

output main {
  file = "pinned.glb"
}
`, h))
	}

	// 1. Correct SHA-256 succeeds.
	proj, err := ast.OpenProject(filepath.Join(dir, "main.gw"), dir)
	if err != nil {
		t.Fatal(err)
	}
	fGood, ds := ast.LowerWith(lang.Parse(makeSrc(goodHash)), ast.Options{Project: proj})
	if diag.HasErrors(ds) {
		t.Fatalf("lower good mesh: %v", ds)
	}
	prod, _, dsBuild := BuildWith(fGood, "", Options{})
	if prod == nil || diag.HasErrors(dsBuild) {
		t.Fatalf("build good mesh failed: %v", dsBuild)
	}

	// 2. Wrong SHA-256 fails closed with GW-LOCK!
	fBad, _ := ast.LowerWith(lang.Parse(makeSrc("0000000000000000000000000000000000000000000000000000000000000000")), ast.Options{Project: proj})
	prodBad, _, dsBad := BuildWith(fBad, "", Options{})
	if prodBad != nil {
		t.Fatalf("expected build refusal on mismatched sha256")
	}
	foundLock := false
	for _, d := range dsBad {
		if d.Code == diag.CodeLock {
			foundLock = true
		}
	}
	if !foundLock {
		t.Fatalf("expected GW-LOCK diagnostic on hash mismatch, got: %v", dsBad)
	}
}

func TestStdLibrariesKitbashBuild(t *testing.T) {
	src := `greenware 1

import "std/hardware" as hw
import "std/architecture" as arch
import "std/organic" as org

asset kitbash {
  title = "Standard library kitbash"
  root = scene
}

material alloy = pbr { base = #778899 roughness = 0.35 metallic = 0.8 }

part scene {
  material = alloy
  hw.hex_bolt(x = -0.6m, y = 0m, z = 0m)
  hw.grommet_ring(x = -0.4m, y = 0.05m, z = 0m)
  hw.gusset_bracket(x = -0.2m, y = 0m, z = 0m)
  hw.bearing_boss(x = 0m, y = 0m, z = 0m)
  hw.bumper_pin(x = 0.2m, y = 0m, z = 0m)
  arch.pedestal_column(x = 0.6m, y = 0m, z = 0m, radius = 0.10m, height = 0.8m)
  arch.bollard_post(x = 1.0m, y = 0m, z = 0m, radius = 0.06m, height = 0.5m)
  arch.stair_tread(x = 0m, y = 0m, z = 0.5m, width = 0.5m, run = 0.2m, thickness = 0.04m)
  org.cushion_block(x = -0.5m, y = 0m, z = 0.5m, width = 0.2m, height = 0.14m, depth = 0.2m)
  org.fillet_hub(x = 0.5m, y = 0m, z = 0.5m, radius = 0.07m, height = 0.10m)
  org.canopy_shell(x = 0m, y = 0.35m, z = 0.5m, span = 0.35m, rise = 0.10m, thickness = 0.015m)
}

output main {
  file = "kitbash.glb"
}
`
	f, ds := ast.Lower(lang.Parse([]byte(src)))
	if diag.HasErrors(ds) {
		t.Fatalf("lower std kitbash: %v", ds)
	}
	prod, _, bds := BuildWith(f, "", Options{})
	if prod == nil || diag.HasErrors(bds) {
		t.Fatalf("build std kitbash: %v", bds)
	}
	if len(prod.Outputs) != 1 || prod.Outputs[0].Files[0].Triangles < 1000 {
		t.Fatalf("unexpected kitbash build product: %+v", prod.Outputs)
	}
}
