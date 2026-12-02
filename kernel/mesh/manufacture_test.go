package mesh

import (
	"math"
	"testing"
)

func makeUnitCube() *Mesh {
	// Watertight 1m x 1m x 1m cube from (0,0,0) to (1,1,1) with outward normals.
	m := &Mesh{
		Positions: []Vec3{
			{0, 0, 0}, {1, 0, 0}, {1, 1, 0}, {0, 1, 0},
			{0, 0, 1}, {1, 0, 1}, {1, 1, 1}, {0, 1, 1},
		},
	}
	type face struct {
		a, b, c, d int32
		n          Vec3
	}
	faces := []face{
		{4, 5, 6, 7, Vec3{0, 0, 1}},  // +Z
		{1, 0, 3, 2, Vec3{0, 0, -1}}, // -Z
		{5, 1, 2, 6, Vec3{1, 0, 0}},  // +X
		{0, 4, 7, 3, Vec3{-1, 0, 0}}, // -X
		{7, 6, 2, 3, Vec3{0, 1, 0}},  // +Y
		{0, 1, 5, 4, Vec3{0, -1, 0}}, // -Y
	}
	for _, f := range faces {
		base := int32(len(m.Corners))
		m.Corners = append(m.Corners,
			Corner{Pos: f.a, Normal: f.n, UV: Vec2{0, 0}},
			Corner{Pos: f.b, Normal: f.n, UV: Vec2{1, 0}},
			Corner{Pos: f.c, Normal: f.n, UV: Vec2{1, 1}},
			Corner{Pos: f.d, Normal: f.n, UV: Vec2{0, 1}},
		)
		m.Tris = append(m.Tris, Tri{base, base + 1, base + 2}, Tri{base, base + 2, base + 3})
		m.Shell = append(m.Shell, 0, 0)
	}
	return m
}

func TestAnalyzeManufacturabilityWatertightCube(t *testing.T) {
	cube := makeUnitCube()
	rep := AnalyzeManufacturability(cube)
	if !rep.Watertight {
		t.Fatalf("expected watertight cube, got boundary=%d non_manifold=%d", rep.BoundaryEdges, rep.NonManifoldEdges)
	}
	if rep.HasErrors() || rep.HasWarnings() {
		t.Fatalf("expected clean cube, got %+v", rep)
	}
	if math.Abs(rep.SurfaceAreaM2-6.0) > 1e-9 {
		t.Fatalf("area = %v, want 6.0", rep.SurfaceAreaM2)
	}
	if math.Abs(rep.SignedVolumeM3-1.0) > 1e-9 {
		t.Fatalf("volume = %v, want 1.0", rep.SignedVolumeM3)
	}
	rep2 := AnalyzeManufacturability(cube)
	if rep != rep2 {
		t.Fatalf("nondeterministic report: %+v vs %+v", rep, rep2)
	}
}

func TestAnalyzeManufacturabilityOpenMesh(t *testing.T) {
	cube := makeUnitCube()
	cube.Tris = cube.Tris[:len(cube.Tris)-2]
	cube.Shell = cube.Shell[:len(cube.Shell)-2]
	rep := AnalyzeManufacturability(cube)
	if rep.Watertight {
		t.Fatalf("expected non-watertight open cube")
	}
	if rep.BoundaryEdges != 4 {
		t.Fatalf("boundary edges = %d, want 4", rep.BoundaryEdges)
	}
	if !rep.HasWarnings() {
		t.Fatalf("expected warnings on open cube")
	}
}
