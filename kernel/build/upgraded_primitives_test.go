package build

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/greenware/kernel/mesh"
)

func assertWatertightAndDeterministic(t *testing.T, name string, buildFn func() (*mesh.Mesh, error)) *mesh.Mesh {
	t.Helper()
	m1, err := buildFn()
	if err != nil {
		t.Fatalf("%s build 1 failed: %v", name, err)
	}
	m2, err := buildFn()
	if err != nil {
		t.Fatalf("%s build 2 failed: %v", name, err)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("%s is non-deterministic across repeated builds", name)
	}
	rep := mesh.AnalyzeManufacturability(m1)
	if !rep.Watertight {
		t.Fatalf("%s not watertight: boundary=%d non_manifold=%d degenerate=%d tris=%d",
			name, rep.BoundaryEdges, rep.NonManifoldEdges, rep.DegenerateTriangles, rep.TriangleCount)
	}
	if rep.SignedVolumeM3 <= 0 {
		t.Fatalf("%s has non-positive signed volume %v (inverted winding?)", name, rep.SignedVolumeM3)
	}
	return m1
}

func TestUpgradedCapsule(t *testing.T) {
	m := assertWatertightAndDeterministic(t, "capsule", func() (*mesh.Mesh, error) {
		return Capsule(CapsuleParams{
			Centre: mesh.Vec3{0, 0.5, 0}, Axis: AxisY,
			Radius: 0.2, Height: 1.0, Segments: 24, Rings: 8,
		})
	})
	lo, hi, ok := m.Bounds()
	if !ok {
		t.Fatal("empty bounds")
	}
	if math.Abs(lo[1]-0.0) > 1e-6 || math.Abs(hi[1]-1.0) > 1e-6 {
		t.Fatalf("capsule Y bounds = [%v, %v], want [0, 1]", lo[1], hi[1])
	}
	// Analytical volume: sphere(r=0.2) + cylinder(r=0.2, h=0.6)
	wantVol := (4.0/3.0)*math.Pi*0.2*0.2*0.2 + math.Pi*0.2*0.2*0.6
	rep := mesh.AnalyzeManufacturability(m)
	if math.Abs(rep.SignedVolumeM3-wantVol)/wantVol > 0.03 {
		t.Fatalf("capsule volume = %v, want ~%v", rep.SignedVolumeM3, wantVol)
	}
}

func TestUpgradedTorusFullAndArc(t *testing.T) {
	full := assertWatertightAndDeterministic(t, "torus-full", func() (*mesh.Mesh, error) {
		return Torus(TorusParams{
			Axis: AxisY, MajorRadius: 0.5, MinorRadius: 0.12,
			MajorSegments: 32, MinorSegments: 16,
		})
	})
	// Analytical torus volume: 2 * pi^2 * R * r^2
	wantVol := 2.0 * math.Pi * math.Pi * 0.5 * 0.12 * 0.12
	rep := mesh.AnalyzeManufacturability(full)
	if math.Abs(rep.SignedVolumeM3-wantVol)/wantVol > 0.04 {
		t.Fatalf("torus volume = %v, want ~%v", rep.SignedVolumeM3, wantVol)
	}

	assertWatertightAndDeterministic(t, "torus-arc", func() (*mesh.Mesh, error) {
		return Torus(TorusParams{
			Axis: AxisZ, MajorRadius: 0.5, MinorRadius: 0.1,
			MajorSegments: 16, MinorSegments: 12, Arc: math.Pi,
		})
	})
}

func TestUpgradedConeAndFrustum(t *testing.T) {
	assertWatertightAndDeterministic(t, "cone", func() (*mesh.Mesh, error) {
		return Cone(ConeParams{Axis: AxisY, Radius: 0.4, Height: 1.0, Segments: 24, Caps: true})
	})
	frust := assertWatertightAndDeterministic(t, "frustum", func() (*mesh.Mesh, error) {
		return Cone(ConeParams{Axis: AxisY, Radius: 0.4, TopRadius: 0.2, Height: 1.0, Segments: 32, Caps: true})
	})
	wantVol := (math.Pi * 1.0 / 3.0) * (0.4*0.4 + 0.4*0.2 + 0.2*0.2)
	rep := mesh.AnalyzeManufacturability(frust)
	if math.Abs(rep.SignedVolumeM3-wantVol)/wantVol > 0.02 {
		t.Fatalf("frustum volume = %v, want ~%v", rep.SignedVolumeM3, wantVol)
	}
}

func TestUpgradedExtrudeConcaveLBracket(t *testing.T) {
	// Concave L-shape: area = 1.0*1.0 - 0.6*0.6 = 0.64 m^2, depth = 0.5m -> vol = 0.32 m^3.
	lProfile := [][2]float64{
		{0, 0}, {1, 0}, {1, 0.4}, {0.4, 0.4}, {0.4, 1}, {0, 1},
	}
	m := assertWatertightAndDeterministic(t, "extrude-L", func() (*mesh.Mesh, error) {
		return Extrude(ExtrudeParams{
			Axis: AxisY, Profile: lProfile, Depth: 0.5, Segments: 2, Caps: true,
		})
	})
	rep := mesh.AnalyzeManufacturability(m)
	if math.Abs(rep.SignedVolumeM3-0.32) > 1e-6 {
		t.Fatalf("L-bracket volume = %v, want 0.32", rep.SignedVolumeM3)
	}
}

func TestUpgradedNURBSSurfaceAndThickShell(t *testing.T) {
	// 3x3 domed rational NURBS patch.
	pts := make([]NURBSPoint, 9)
	for j := 0; j < 3; j++ {
		for i := 0; i < 3; i++ {
			x := float64(i-1) * 0.5
			z := float64(j-1) * 0.5
			y := 0.0
			w := 1.0
			if i == 1 && j == 1 {
				y = 0.4
				w = 1.5
			}
			pts[j*3+i] = NURBSPoint{Pos: mesh.Vec3{x, y, z}, Weight: w}
		}
	}
	// Open sheet check.
	sheet, err := NURBSSurface(NURBSSurfaceParams{
		PointsU: 3, PointsV: 3, DegreeU: 2, DegreeV: 2, Points: pts, SegU: 12, SegV: 12,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sheet.TriangleCount() != 12*12*2 {
		t.Fatalf("NURBS sheet tris = %d, want %d", sheet.TriangleCount(), 12*12*2)
	}

	// Thickened closed shell check (watertight!).
	assertWatertightAndDeterministic(t, "nurbs-shell", func() (*mesh.Mesh, error) {
		return NURBSSurface(NURBSSurfaceParams{
			PointsU: 3, PointsV: 3, DegreeU: 2, DegreeV: 2, Points: pts,
			SegU: 10, SegV: 10, Thickness: 0.04,
		})
	})
}

func TestUpgradedSubdivideCatmullClark(t *testing.T) {
	box, err := Box(BoxParams{Size: mesh.Vec3{1, 1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	sub := assertWatertightAndDeterministic(t, "subdiv-box", func() (*mesh.Mesh, error) {
		return Subdivide(box, SubdivideOptions{Levels: 2})
	})
	// Level 2 Catmull-Clark on a 6-quad cube: 6 * 16 = 96 quads = 192 triangles!
	if sub.TriangleCount() != 192 {
		t.Fatalf("subdiv cube tris = %d, want 192 (coplanar quad recovery)", sub.TriangleCount())
	}
	// Volume of level-2 Catmull-Clark subdivided unit cube is ~0.350 (sphere of radius ~0.437).
	rep := mesh.AnalyzeManufacturability(sub)
	if rep.SignedVolumeM3 <= 0.30 || rep.SignedVolumeM3 >= 0.45 {
		t.Fatalf("unexpected subdivided cube volume %v", rep.SignedVolumeM3)
	}
}

func TestUpgradedSDFSmoothUnionAndSubtract(t *testing.T) {
	// Rounded bracket block with smooth-joined boss and drilled vertical hole!
	root := SDFNode{
		Kind: SDFSubtract,
		Children: []SDFNode{
			{
				Kind:   SDFSmoothUnion,
				Smooth: 0.08,
				Children: []SDFNode{
					{Kind: SDFBox, Size: mesh.Vec3{0.6, 0.2, 0.4}, Round: 0.02},
					{Kind: SDFCylinder, Centre: mesh.Vec3{0, 0.12, 0}, Radius: 0.16, Height: 0.28},
				},
			},
			{Kind: SDFCylinder, Centre: mesh.Vec3{0, 0.05, 0}, Radius: 0.07, Height: 0.6},
		},
	}
	m := assertWatertightAndDeterministic(t, "sdf-bracket", func() (*mesh.Mesh, error) {
		return BuildSDF(SDFParams{Root: root, Resolution: 28})
	})
	if m.TriangleCount() < 200 {
		t.Fatalf("expected rich SDF surface, got only %d tris", m.TriangleCount())
	}
}

func TestUpgradedBooleanBSPAndVolumetric(t *testing.T) {
	a, err := Box(BoxParams{Size: mesh.Vec3{1, 1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Box(BoxParams{Centre: mesh.Vec3{0.4, 0, 0}, Size: mesh.Vec3{0.8, 0.5, 0.5}})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Exact polyhedral BSP subtract: volume = 1.0 - (0.5 * 0.5 * 0.5) = 0.875 m^3
	//    (since b spans x in [0.0, 0.8], overlap with a [-0.5, 0.5] is x in [0, 0.5] = 0.5m).
	bspSub, err := Boolean(BoolSubtract, a, b, BooleanOptions{Resolution: 0})
	if err != nil {
		t.Fatalf("BSP subtract failed: %v", err)
	}
	bspSub2, _ := Boolean(BoolSubtract, a, b, BooleanOptions{Resolution: 0})
	if !reflect.DeepEqual(bspSub, bspSub2) {
		t.Fatalf("BSP subtract is non-deterministic")
	}
	repBSP := mesh.AnalyzeManufacturability(bspSub)
	if math.Abs(repBSP.SignedVolumeM3-0.875) > 0.01 {
		t.Fatalf("BSP subtract volume = %v, want 0.875", repBSP.SignedVolumeM3)
	}

	// 2. Watertight volumetric boolean subtract!
	volSub := assertWatertightAndDeterministic(t, "vol-boolean-sub", func() (*mesh.Mesh, error) {
		return Boolean(BoolSubtract, a, b, BooleanOptions{Resolution: 22})
	})
	repVol := mesh.AnalyzeManufacturability(volSub)
	if math.Abs(repVol.SignedVolumeM3-0.875) > 0.06 {
		t.Fatalf("volumetric subtract volume = %v, want ~0.875", repVol.SignedVolumeM3)
	}
}

func TestUpgradedImportGLB(t *testing.T) {
	glbPath := filepath.Join("..", "..", "dist", "field-beacon", "amber.glb")
	data, err := os.ReadFile(glbPath)
	if err != nil {
		t.Skip("amber.glb absent:", err)
	}
	m, err := ImportGLB(data, ImportGLBOptions{NormalizeHeight: 2.0, CenterOrigin: true})
	if err != nil {
		t.Fatalf("ImportGLB failed: %v", err)
	}
	lo, hi, ok := m.Bounds()
	if !ok {
		t.Fatal("empty imported bounds")
	}
	if math.Abs((hi[1]-lo[1])-2.0) > 1e-4 {
		t.Fatalf("normalized height = %v, want 2.0", hi[1]-lo[1])
	}
	if math.Abs(lo[1]) > 1e-4 {
		t.Fatalf("centered min Y = %v, want 0", lo[1])
	}
}
