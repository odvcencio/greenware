package compiler_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
)

func TestP13MeshCacheBitIdenticalAndCancellation(t *testing.T) {
	bracketPath := filepath.Join("..", "examples", "bracket", "bracket.gw")
	src, err := os.ReadFile(bracketPath)
	if err != nil {
		t.Fatalf("read bracket.gw: %v", err)
	}
	f, ds := ast.Lower(lang.Parse(src))
	if diag.HasErrors(ds) {
		t.Fatalf("lower failed: %v", ds)
	}

	// 1. Cold build (no cache).
	cold, _, dsCold := compiler.BuildWith(f, "", compiler.Options{})
	if diag.HasErrors(dsCold) || cold == nil || len(cold.Outputs) == 0 {
		t.Fatalf("cold build failed: %v", dsCold)
	}
	if cold.Outputs[0].Resolved == nil {
		t.Fatal("expected BuildWith to populate OutputProduct.Resolved")
	}

	// 2. First build with cache populates entries (misses > 0, hits == 0).
	cache := compiler.NewMeshCache(64)
	p1, _, ds1 := compiler.BuildWith(f, "", compiler.Options{Cache: cache})
	if diag.HasErrors(ds1) || p1 == nil {
		t.Fatalf("cache populate build failed: %v", ds1)
	}
	if p1.Outputs[0].Files[0].SHA256 != cold.Outputs[0].Files[0].SHA256 {
		t.Fatalf("populated cache GLB SHA differs from cold: %s vs %s", p1.Outputs[0].Files[0].SHA256, cold.Outputs[0].Files[0].SHA256)
	}
	st1 := cache.Stats()
	if st1.Misses == 0 || st1.Entries == 0 {
		t.Fatalf("expected cache population, got %+v", st1)
	}

	// 3. Second warm build hits cache AND produces bit-for-bit identical GLB SHA-256!
	p2, _, ds2 := compiler.BuildWith(f, "", compiler.Options{Cache: cache})
	if diag.HasErrors(ds2) || p2 == nil {
		t.Fatalf("warm cache build failed: %v", ds2)
	}
	if p2.Outputs[0].Files[0].SHA256 != cold.Outputs[0].Files[0].SHA256 {
		t.Fatalf("warm cache GLB SHA differs from cold: %s vs %s", p2.Outputs[0].Files[0].SHA256, cold.Outputs[0].Files[0].SHA256)
	}
	st2 := cache.Stats()
	if st2.Hits < uint64(st1.Entries) {
		t.Fatalf("expected warm build cache hits >= %d, got %+v", st1.Entries, st2)
	}

	// 4. Cancelled context aborts compilation cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pc, _, dsc := compiler.BuildWith(f, "", compiler.Options{Cache: cache, Context: ctx})
	if pc != nil || !diag.HasErrors(dsc) {
		t.Fatalf("expected cancelled context to abort build, got prod=%v diags=%v", pc != nil, dsc)
	}
}

func TestPass3EllipsoidFloorFIRAndInstanceCacheInvalidation(t *testing.T) {
	// 1. Ellipsoid default length unit switch (m vs mm) with explicit metre radii
	// MUST produce distinct FIR hashes AND distinct warm-cached meshes matching cold builds!
	makeEllip := func(unit string) []byte {
		return []byte(`greenware 1
asset ellip_unit {
  root = body
  length = ` + unit + `
}
material m = pbr { base = #8899aa roughness = 0.4 metallic = 0.2 }
part body {
  ellipsoid e {
    material = m
    radii = (0.0005m, 0.0005m, 0.0005m)
    segments = 12
    rings = 8
  }
}
output main { file = "e.glb" }
`)
	}
	fM, dsM := ast.Lower(lang.Parse(makeEllip("m")))
	fMM, dsMM := ast.Lower(lang.Parse(makeEllip("mm")))
	if diag.HasErrors(dsM) || diag.HasErrors(dsMM) {
		t.Fatalf("lower failed: %v / %v", dsM, dsMM)
	}
	cache := compiler.NewMeshCache(64)
	coldM, _, _ := compiler.BuildWith(fM, "", compiler.Options{})
	coldMM, _, _ := compiler.BuildWith(fMM, "", compiler.Options{})
	if coldM == nil || coldMM == nil {
		t.Fatal("cold ellipsoid builds failed")
	}
	warmM, _, _ := compiler.BuildWith(fM, "", compiler.Options{Cache: cache})
	warmMM, _, _ := compiler.BuildWith(fMM, "", compiler.Options{Cache: cache})
	if warmM.Outputs[0].Files[0].SHA256 != coldM.Outputs[0].Files[0].SHA256 {
		t.Fatalf("warm m build drifted from cold")
	}
	if warmMM.Outputs[0].Files[0].SHA256 != coldMM.Outputs[0].Files[0].SHA256 {
		t.Fatalf("warm mm build reused stale length=m cached ellipsoid mesh!")
	}

	// 2. Boolean referencing an `instance` MUST NOT serve stale cached geometry
	// when the referenced part definition changes!
	makeInstBool := func(defSize string) []byte {
		return []byte(`greenware 1
asset inst_bool { root = body length = m }
material m = pbr { base = #8899aa roughness = 0.4 metallic = 0.2 }
part cutter {
  box b { material = m size = (` + defSize + `, ` + defSize + `, ` + defSize + `) }
}
part body {
  boolean cut {
    material = m
    op = subtract
    resolution = 20
    box base { material = m size = (0.10m, 0.10m, 0.10m) }
    instance { of = cutter at = (0.04m, 0m, 0m) }
  }
}
output main { file = "b.glb" }
`)
	}
	f1, ds1 := ast.Lower(lang.Parse(makeInstBool("0.04m")))
	f2, ds2 := ast.Lower(lang.Parse(makeInstBool("0.08m")))
	if diag.HasErrors(ds1) || diag.HasErrors(ds2) {
		t.Fatalf("lower inst bool: %v / %v", ds1, ds2)
	}
	cold2, _, _ := compiler.BuildWith(f2, "", compiler.Options{})
	if cold2 == nil {
		t.Fatal("cold inst bool 2 failed")
	}
	_, _, _ = compiler.BuildWith(f1, "", compiler.Options{Cache: cache})
	warm2, _, _ := compiler.BuildWith(f2, "", compiler.Options{Cache: cache})
	if warm2 == nil || warm2.Outputs[0].Files[0].SHA256 != cold2.Outputs[0].Files[0].SHA256 {
		t.Fatalf("warm boolean containing instance returned stale mesh after definition changed!")
	}
}
