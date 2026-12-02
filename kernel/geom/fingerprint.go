package geom

import (
	"math"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// FingerprintDim is the fixed dimension of Greenware's deterministic geometric
// shape descriptor. It feeds CorkScrewDB's vector channel directly without
// requiring any neural model.
const FingerprintDim = 64

// FingerprintSummary carries the 64D L2-normalized vector plus human-readable
// geometric invariants extracted from a surface.
type FingerprintSummary struct {
	Vector        [FingerprintDim]float32 `json:"vector"`
	BoundsMin     [3]float64              `json:"bounds_min"`
	BoundsMax     [3]float64              `json:"bounds_max"`
	Size          [3]float64              `json:"size"`
	Diagonal      float64                 `json:"diagonal"`
	SurfaceAreaM2 float64                 `json:"surface_area_m2"`
	VolumeM3      float64                 `json:"volume_m3"`
	Triangles     int                     `json:"triangles"`
	Watertight    bool                    `json:"watertight"`
	Sockets       int                     `json:"sockets"`
}

// Fingerprint computes a strictly deterministic, pure-Go 64-dimensional shape
// descriptor from triangles (and optional socket count + watertight flag):
//
//   - [0..3]:   Sorted bounding-box aspect ratios + compactness (area^(3/2)/vol or fill ratio)
//   - [4..7]:   Principal spread / centroid-offset descriptors along sorted axes
//   - [8..23]:  16-bin area-weighted normal orientation distribution (octant + axial elevation)
//   - [24..55]: 32-bin deterministic D2 pairwise surface-point distance histogram
//   - [56..63]: Topological & structural features (log triangle count, watertight, socket density,
//     surface-to-box-area ratio, signed-volume fill, symmetry across X/Y/Z planes)
//
// All arithmetic avoids FMA fusion and map iteration, so amd64 and arm64
// produce identical float32 bits.
func Fingerprint(tris []Tri, socketCount int, watertight bool) FingerprintSummary {
	var out FingerprintSummary
	out.Triangles = len(tris)
	out.Sockets = socketCount
	out.Watertight = watertight
	if len(tris) == 0 {
		return out
	}

	// Pass 1: bounds, area, volume, centroid, normal histogram, and deterministic sample points.
	lo := tris[0][0]
	hi := tris[0][0]
	var totalArea, signedVol float64
	var centroid Vec
	var normalBins [16]float64

	type triInfo struct {
		center Vec
		area   float64
	}
	infos := make([]triInfo, 0, len(tris))

	for _, tr := range tris {
		for k := 0; k < 3; k++ {
			p := tr[k]
			for a := 0; a < 3; a++ {
				if p[a] < lo[a] {
					lo[a] = p[a]
				}
				if p[a] > hi[a] {
					hi[a] = p[a]
				}
			}
		}
		e1 := mesh.Sub(tr[1], tr[0])
		e2 := mesh.Sub(tr[2], tr[0])
		cr := mesh.Cross(e1, e2)
		cl := det.Sqrt(float64(cr[0]*cr[0]) + float64(cr[1]*cr[1]) + float64(cr[2]*cr[2]))
		area := float64(0.5 * cl)
		if area <= 1e-14 {
			continue
		}
		c := Vec{
			(tr[0][0] + tr[1][0] + tr[2][0]) / 3.0,
			(tr[0][1] + tr[1][1] + tr[2][1]) / 3.0,
			(tr[0][2] + tr[1][2] + tr[2][2]) / 3.0,
		}
		totalArea += area
		signedVol += mesh.Dot(tr[0], mesh.Cross(tr[1], tr[2])) / 6.0
		centroid[0] += float64(c[0] * area)
		centroid[1] += float64(c[1] * area)
		centroid[2] += float64(c[2] * area)
		infos = append(infos, triInfo{center: c, area: area})

		// 16-bin normal histogram: 8 octants x 2 steepness bands (|ny| >= 0.5 vs < 0.5).
		nx, ny, nz := cr[0]/cl, cr[1]/cl, cr[2]/cl
		bin := 0
		if nx >= 0 {
			bin |= 1
		}
		if ny >= 0 {
			bin |= 2
		}
		if nz >= 0 {
			bin |= 4
		}
		if math.Abs(ny) >= 0.5 {
			bin |= 8
		}
		normalBins[bin] += area
	}

	size := Vec{hi[0] - lo[0], hi[1] - lo[1], hi[2] - lo[2]}
	diag := det.Sqrt(float64(size[0]*size[0]) + float64(size[1]*size[1]) + float64(size[2]*size[2]))
	out.BoundsMin = [3]float64(lo)
	out.BoundsMax = [3]float64(hi)
	out.Size = [3]float64(size)
	out.Diagonal = diag
	out.SurfaceAreaM2 = totalArea
	out.VolumeM3 = math.Abs(signedVol)

	if diag <= 1e-12 || totalArea <= 1e-14 {
		return out
	}
	centroid = Vec{centroid[0] / totalArea, centroid[1] / totalArea, centroid[2] / totalArea}
	boxCenter := Vec{
		float64((lo[0] + hi[0]) * 0.5),
		float64((lo[1] + hi[1]) * 0.5),
		float64((lo[2] + hi[2]) * 0.5),
	}

	var raw [FingerprintDim]float64

	// [0..3]: Sorted bounding box proportions + box-area ratio.
	dims := []float64{size[0], size[1], size[2]}
	sort.Float64s(dims) // ascending: small, med, large
	maxDim := dims[2]
	if maxDim < 1e-12 {
		maxDim = 1e-12
	}
	raw[0] = dims[0] / maxDim
	raw[1] = dims[1] / maxDim
	raw[2] = size[1] / diag // verticality (Y height / diagonal)
	raw[3] = (size[0] + size[2]) / float64(2*diag)

	// [4..7]: Area-weighted variance along X, Y, Z normalized by diagonal, plus centroid offset.
	var varX, varY, varZ float64
	for _, in := range infos {
		dx := in.center[0] - centroid[0]
		dy := in.center[1] - centroid[1]
		dz := in.center[2] - centroid[2]
		varX += float64(float64(dx*dx) * in.area)
		varY += float64(float64(dy*dy) * in.area)
		varZ += float64(float64(dz*dz) * in.area)
	}
	invDiag := 1.0 / diag
	raw[4] = float64(det.Sqrt(varX/totalArea) * invDiag)
	raw[5] = float64(det.Sqrt(varY/totalArea) * invDiag)
	raw[6] = float64(det.Sqrt(varZ/totalArea) * invDiag)
	offC := mesh.Sub(centroid, boxCenter)
	raw[7] = float64(det.Sqrt(float64(offC[0]*offC[0])+float64(offC[1]*offC[1])+float64(offC[2]*offC[2])) * invDiag)

	// [8..23]: 16-bin area-weighted normal orientation distribution.
	for i := 0; i < 16; i++ {
		raw[8+i] = normalBins[i] / totalArea
	}

	// [24..55]: 32-bin deterministic D2 pairwise distance histogram over up to 96
	// evenly area-stratified surface points.
	const maxSamples = 96
	samples := make([]Vec, 0, maxSamples)
	if len(infos) <= maxSamples {
		for _, in := range infos {
			samples = append(samples, in.center)
		}
	} else {
		// Deterministic cumulative-area stratified sampling.
		step := totalArea / float64(maxSamples)
		acc := 0.0
		nextTarget := float64(step * 0.5)
		for _, in := range infos {
			acc += in.area
			for len(samples) < maxSamples && acc >= nextTarget {
				samples = append(samples, in.center)
				nextTarget += step
			}
		}
	}
	var d2Bins [32]float64
	pairs := 0
	for i := 0; i < len(samples); i++ {
		for j := i + 1; j < len(samples); j++ {
			d := mesh.Sub(samples[i], samples[j])
			dist := float64(det.Sqrt(float64(d[0]*d[0])+float64(d[1]*d[1])+float64(d[2]*d[2])) * invDiag)
			b := int(float64(dist * 32.0))
			if b < 0 {
				b = 0
			} else if b >= 32 {
				b = 31
			}
			d2Bins[b]++
			pairs++
		}
	}
	if pairs > 0 {
		invPairs := 1.0 / float64(pairs)
		for i := 0; i < 32; i++ {
			raw[24+i] = float64(d2Bins[i] * invPairs)
		}
	}

	// [56..63]: Structural & symmetry features.
	boxArea := float64(2 * (float64(size[0]*size[1]) + float64(size[1]*size[2]) + float64(size[2]*size[0])))
	if boxArea > 1e-12 {
		r := totalArea / boxArea
		if r > 4 {
			r = 4
		}
		raw[56] = float64(r * 0.25)
	}
	boxVol := float64(float64(size[0]*size[1]) * size[2])
	if boxVol > 1e-12 {
		r := math.Abs(signedVol) / boxVol
		if r > 1 {
			r = 1
		}
		raw[57] = r
	}
	if watertight {
		raw[58] = 1.0
	}
	// Complexity proxy in [0, 1].
	raw[59] = float64(len(tris)) / (float64(len(tris)) + 500.0)
	// Socket presence & density proxy.
	raw[60] = float64(socketCount) / (float64(socketCount) + 4.0)

	// Approximate reflection symmetry across X, Y, Z about boxCenter using samples.
	for axis := 0; axis < 3; axis++ {
		if len(samples) == 0 {
			continue
		}
		symSum := 0.0
		for _, p := range samples {
			q := p
			q[axis] = float64(2*boxCenter[axis]) - p[axis]
			best := math.Inf(1)
			for _, o := range samples {
				d := mesh.Sub(q, o)
				dd := float64(d[0]*d[0]) + float64(d[1]*d[1]) + float64(d[2]*d[2])
				if dd < best {
					best = dd
				}
			}
			symSum += float64(det.Sqrt(best) * invDiag)
		}
		meanErr := symSum / float64(len(samples))
		score := 1.0 - float64(meanErr*4.0)
		if score < 0 {
			score = 0
		}
		raw[61+axis] = score
	}

	// L2-normalize into float32 vector.
	var normSq float64
	for i := 0; i < FingerprintDim; i++ {
		normSq += float64(raw[i] * raw[i])
	}
	norm := det.Sqrt(normSq)
	if norm > 1e-12 {
		for i := 0; i < FingerprintDim; i++ {
			out.Vector[i] = det.Round32(raw[i] / norm)
		}
	}
	return out
}

// FingerprintMesh computes Fingerprint directly from a kernel mesh.
func FingerprintMesh(m *mesh.Mesh, socketCount int) FingerprintSummary {
	if m == nil {
		return FingerprintSummary{}
	}
	tris := make([]Tri, len(m.Tris))
	for i := range m.Tris {
		a, b, c := m.TriPositions(i)
		tris[i] = Tri{a, b, c}
	}
	rep := mesh.AnalyzeManufacturability(m)
	return Fingerprint(tris, socketCount, rep.Watertight)
}
