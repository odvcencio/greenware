package geom

import (
	"math"
	"testing"

	"m31labs.dev/greenware/kernel/mesh"
)

func boxTris(sx, sy, sz float64) []Tri {
	p := [8]Vec{
		{0, 0, 0}, {sx, 0, 0}, {sx, sy, 0}, {0, sy, 0},
		{0, 0, sz}, {sx, 0, sz}, {sx, sy, sz}, {0, sy, sz},
	}
	quads := [6][4]int{
		{4, 5, 6, 7}, {1, 0, 3, 2}, {5, 1, 2, 6},
		{0, 4, 7, 3}, {7, 6, 2, 3}, {0, 1, 5, 4},
	}
	var out []Tri
	for _, q := range quads {
		out = append(out, Tri{p[q[0]], p[q[1]], p[q[2]]})
		out = append(out, Tri{p[q[0]], p[q[2]], p[q[3]]})
	}
	return out
}

func cosine(a, b [FingerprintDim]float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

func TestFingerprintDeterministicAndNormalized(t *testing.T) {
	cube := boxTris(1, 1, 1)
	fp1 := Fingerprint(cube, 2, true)
	fp2 := Fingerprint(cube, 2, true)
	if fp1.Vector != fp2.Vector {
		t.Fatalf("fingerprint vectors differ across identical runs")
	}
	var normSq float64
	for _, v := range fp1.Vector {
		normSq += float64(v) * float64(v)
	}
	if math.Abs(math.Sqrt(normSq)-1.0) > 1e-5 {
		t.Fatalf("L2 norm = %v, want 1.0", math.Sqrt(normSq))
	}
	if math.Abs(fp1.SurfaceAreaM2-6.0) > 1e-6 {
		t.Fatalf("area = %v, want 6.0", fp1.SurfaceAreaM2)
	}
	if math.Abs(fp1.VolumeM3-1.0) > 1e-6 {
		t.Fatalf("volume = %v, want 1.0", fp1.VolumeM3)
	}
}

func TestFingerprintSimilaritySeparatesShapes(t *testing.T) {
	cubeA := Fingerprint(boxTris(1, 1, 1), 0, true)
	cubeB := Fingerprint(boxTris(1.05, 1.0, 0.98), 0, true)
	tallPillar := Fingerprint(boxTris(0.1, 4.0, 0.1), 0, true)

	simClose := cosine(cubeA.Vector, cubeB.Vector)
	simFar := cosine(cubeA.Vector, tallPillar.Vector)
	if simClose <= simFar {
		t.Fatalf("expected near-cube similarity (%v) > tall-pillar similarity (%v)", simClose, simFar)
	}
}

func TestBVHPointDistance(t *testing.T) {
	tris := boxTris(1, 1, 1)
	bvh := NewBVH(tris)
	if d := bvh.PointDistance(mesh.Vec3{0.5, 0.5, 1.0}); d > 1e-9 {
		t.Fatalf("on-surface point distance = %v, want 0", d)
	}
	if d := bvh.PointDistance(mesh.Vec3{0.5, 0.5, 3.0}); math.Abs(d-2.0) > 1e-9 {
		t.Fatalf("distance = %v, want 2.0", d)
	}
}

func TestFingerprintV2RotationScaleOrderInvariant(t *testing.T) {
	base := boxTris(0.4, 1.2, 0.2)
	fpBase := Fingerprint(base, 0, true)
	if fpBase.Schema != FingerprintSchemaV2 {
		t.Fatalf("schema = %q, want %q", fpBase.Schema, FingerprintSchemaV2)
	}

	// 1. Scale by 5x and translate by (10, -3, 7).
	scaled := make([]Tri, len(base))
	for i, tr := range base {
		for k := 0; k < 3; k++ {
			scaled[i][k] = Vec{tr[k][0]*5 + 10, tr[k][1]*5 - 3, tr[k][2]*5 + 7}
		}
	}
	fpScaled := Fingerprint(scaled, 0, true)
	if sim := cosine(fpBase.Vector, fpScaled.Vector); sim < 0.9999 {
		t.Fatalf("scale+translate invariance failed: cosine = %.6f", sim)
	}

	// 2. Arbitrary 3D rotation (37deg about X then 61deg about Y) + reversed triangle order.
	ax, ay := 37.0*math.Pi/180.0, 61.0*math.Pi/180.0
	cx, sx := math.Cos(ax), math.Sin(ax)
	cy, sy := math.Cos(ay), math.Sin(ay)
	rot := make([]Tri, len(base))
	for i, tr := range base {
		var rt Tri
		for k := 0; k < 3; k++ {
			p := tr[k]
			y1 := p[1]*cx - p[2]*sx
			z1 := p[1]*sx + p[2]*cx
			x2 := p[0]*cy + z1*sy
			z2 := -p[0]*sy + z1*cy
			rt[k] = Vec{x2, y1, z2}
		}
		rot[len(base)-1-i] = rt
	}
	fpRot := Fingerprint(rot, 0, true)
	if sim := cosine(fpBase.Vector, fpRot.Vector); sim < 0.999 {
		t.Fatalf("rotation+permutation invariance failed: cosine = %.6f", sim)
	}

	// 3. Repeated-eigenvalue degenerate symmetry (closed unit cube rotated 45deg about Z):
	//    must stay strictly SO(3) rotation-invariant (cosine > 0.9999)!
	cube := boxTris(1, 1, 1)
	fpCube := Fingerprint(cube, 0, true)
	a45 := 45.0 * math.Pi / 180.0
	c45, s45 := math.Cos(a45), math.Sin(a45)
	cubeRot := make([]Tri, len(cube))
	for i, tr := range cube {
		for k := 0; k < 3; k++ {
			p := tr[k]
			cubeRot[i][k] = Vec{p[0]*c45 - p[1]*s45, p[0]*s45 + p[1]*c45, p[2]}
		}
	}
	fpCubeRot := Fingerprint(cubeRot, 0, true)
	if sim := cosine(fpCube.Vector, fpCubeRot.Vector); sim < 0.9999 {
		t.Fatalf("45deg-rotated cube invariance failed: cosine = %.6f", sim)
	}

	// 4. Open triangle translated from z=0 to z=1: volume and compactness MUST remain 0
	//    and descriptor MUST remain strictly translation-invariant!
	triZ0 := []Tri{{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}}}
	triZ1 := []Tri{{{0, 0, 1}, {1, 0, 1}, {0, 1, 1}}}
	fpZ0 := Fingerprint(triZ0, 0, false)
	fpZ1 := Fingerprint(triZ1, 0, false)
	if fpZ0.VolumeM3 != 0 || fpZ1.VolumeM3 != 0 || fpZ0.Compactness != 0 || fpZ1.Compactness != 0 {
		t.Fatalf("open mesh reported nonzero volume/compactness: z0=(%v,%v) z1=(%v,%v)", fpZ0.VolumeM3, fpZ0.Compactness, fpZ1.VolumeM3, fpZ1.Compactness)
	}
	if sim := cosine(fpZ0.Vector, fpZ1.Vector); sim < 0.9999 {
		t.Fatalf("open triangle translation invariance failed: cosine = %.6f", sim)
	}

	// 5. Invalid/NaN coordinates and OOB mesh indices must never panic.
	nanTri := []Tri{{{math.NaN(), 0, 0}, {1, 0, 0}, {0, 1, 0}}}
	_ = Fingerprint(nanTri, 0, false)
	badMesh := &mesh.Mesh{
		Positions: []mesh.Vec3{{0, 0, 0}},
		Corners:   []mesh.Corner{{Pos: 99}},
		Tris:      []mesh.Tri{{0, 5, 9}},
	}
	_ = FingerprintMesh(badMesh, 0)
}
