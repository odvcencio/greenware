package build

import (
	"errors"
	"fmt"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// TorusParams describes a torus centred on Centre whose ring lies in the plane
// perpendicular to Axis. MajorRadius is the centre-to-tube-centre radius;
// MinorRadius is the tube radius. Arc in radians defaults to a full 2*pi ring
// when <= 0 or >= 2*pi; a partial arc is capped flat at both ends so the mesh
// stays watertight.
type TorusParams struct {
	Centre        mesh.Vec3
	Axis          Axis
	MajorRadius   float64
	MinorRadius   float64
	MajorSegments int // steps around the major ring (>= 3)
	MinorSegments int // steps around the minor tube (>= 3)
	ArcStart      float64
	Arc           float64
}

// Torus builds a watertight torus (full or capped partial arc) as one closed
// shell with outward winding, analytical unit normals, and continuous UVs.
// Upgraded from Kiln's torus primitive with deterministic math and watertight
// seam sharing.
func Torus(p TorusParams) (*mesh.Mesh, error) {
	if !(p.MajorRadius > 0) || !(p.MinorRadius > 0) {
		return nil, errors.New("build: torus major and minor radii must be positive")
	}
	if p.MinorRadius >= p.MajorRadius {
		return nil, fmt.Errorf("build: torus minor radius %g must be less than major radius %g", p.MinorRadius, p.MajorRadius)
	}
	maj := p.MajorSegments
	minSeg := p.MinorSegments
	if maj < 3 || minSeg < 3 {
		return nil, errors.New("build: torus needs at least 3 major and 3 minor segments")
	}

	const twoPi = 6.283185307179586
	full := p.Arc <= 0 || p.Arc >= twoPi-1e-9
	if full {
		// Build a full closed torus directly with Greenware's revolve engine so
		// the minor tube loop shares row 0's positions (watertight!) while
		// keeping distinct seam UVs (v = 0 and v = 1).
		rows := make([]revRow, minSeg+1)
		for j := 0; j < minSeg; j++ {
			// Travel downward on the outside (-Y) -> outer (+R) -> top (+Y) -> inner (-R)
			// so counter-clockwise band winding points strictly outward.
			s, c := mesh.SinCosTurn(j, minSeg)
			// Angle phi = -pi/2 + 2*pi*j/minSeg:
			// cos(phi) = sin(2*pi*j/minSeg) = s, sin(phi) = -cos(2*pi*j/minSeg) = -c
			nr := s
			ny := -c
			rows[j] = revRow{
				R:     p.MajorRadius + float64(p.MinorRadius*nr),
				Y:     float64(p.MinorRadius * ny),
				NR:    nr,
				NY:    ny,
				V:     float64(j) / float64(minSeg),
				Share: -1,
			}
		}
		rows[minSeg] = rows[0]
		rows[minSeg].V = 1
		rows[minSeg].Share = 0
		bands := make([][2]int, minSeg)
		for j := 0; j < minSeg; j++ {
			bands[j] = [2]int{j, j + 1}
		}
		rv, err := revolve(rows, maj, bands)
		if err != nil {
			return nil, err
		}
		return place(rv.m, p.Axis, p.Centre), nil
	}

	// Partial arc torus with flat end caps (watertight closed solid).
	m := &mesh.Mesh{}
	arc := p.Arc
	if arc <= 1e-6 {
		return nil, errors.New("build: torus arc must be positive")
	}
	ringPos := make([][]int32, maj+1)
	ringCorner := make([][]int32, maj+1)
	for i := 0; i <= maj; i++ {
		u := float64(i) / float64(maj)
		theta := p.ArcStart + float64(u*arc)
		st, ct := det.Sin(theta), det.Cos(theta)
		// Radial direction (st, 0, ct) matches revolve (+Z at theta=0, toward +X).
		ringPos[i] = make([]int32, minSeg)
		ringCorner[i] = make([]int32, minSeg+1)
		for j := 0; j <= minSeg; j++ {
			s, c := mesh.SinCosTurn(j%minSeg, minSeg)
			nr, ny := s, -c
			r := p.MajorRadius + float64(p.MinorRadius*nr)
			pos := mesh.Vec3{float64(r * st), float64(p.MinorRadius * ny), float64(r * ct)}
			nrm := mesh.Vec3{float64(nr * st), ny, float64(nr * ct)}
			var pi int32
			if j < minSeg {
				pi = int32(len(m.Positions))
				m.Positions = append(m.Positions, pos)
				ringPos[i][j] = pi
			} else {
				pi = ringPos[i][0]
			}
			ci := int32(len(m.Corners))
			m.Corners = append(m.Corners, mesh.Corner{Pos: pi, Normal: nrm, UV: mesh.Vec2{u, float64(j) / float64(minSeg)}})
			ringCorner[i][j] = ci
		}
	}
	for i := 0; i < maj; i++ {
		for j := 0; j < minSeg; j++ {
			c00 := ringCorner[i][j]
			c01 := ringCorner[i][j+1]
			c10 := ringCorner[i+1][j]
			c11 := ringCorner[i+1][j+1]
			m.Tris = append(m.Tris, mesh.Tri{c00, c10, c11}, mesh.Tri{c00, c11, c01})
			m.Shell = append(m.Shell, 0, 0)
		}
	}
	// End caps at i=0 (facing -tangent) and i=maj (facing +tangent).
	addTorusCap := func(ringIdx int, theta float64, endCap bool) {
		st, ct := det.Sin(theta), det.Cos(theta)
		// Tangent along increasing theta is (ct, 0, -st).
		nrm := mesh.Vec3{-ct, 0, st}
		if endCap {
			nrm = mesh.Vec3{ct, 0, -st}
		}
		capCorners := make([]int32, minSeg)
		for j := 0; j < minSeg; j++ {
			s, c := mesh.SinCosTurn(j, minSeg)
			u := 0.5 + float64(0.5*s)
			v := 0.5 - float64(0.5*c)
			ci := int32(len(m.Corners))
			m.Corners = append(m.Corners, mesh.Corner{Pos: ringPos[ringIdx][j], Normal: nrm, UV: mesh.Vec2{u, v}})
			capCorners[j] = ci
		}
		for j := 1; j+1 < minSeg; j++ {
			if endCap {
				m.Tris = append(m.Tris, mesh.Tri{capCorners[0], capCorners[j+1], capCorners[j]})
			} else {
				m.Tris = append(m.Tris, mesh.Tri{capCorners[0], capCorners[j], capCorners[j+1]})
			}
			m.Shell = append(m.Shell, 0)
		}
	}
	addTorusCap(0, p.ArcStart, false)
	addTorusCap(maj, p.ArcStart+arc, true)
	return place(m, p.Axis, p.Centre), nil
}

// RetessellateTorus reduces torus major and minor segments within maxError.
func RetessellateTorus(p TorusParams, maxError float64) TorusParams {
	outer := p.MajorRadius + p.MinorRadius
	if p.Arc > 0 && p.Arc < spanCircle-1e-9 {
		p.MajorSegments = Fewest(outer, p.Arc, p.MajorSegments, 3, maxError)
	} else {
		p.MajorSegments = CircleSegments(outer, p.MajorSegments, maxError)
	}
	p.MinorSegments = CircleSegments(p.MinorRadius, p.MinorSegments, maxError)
	return p
}
