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
