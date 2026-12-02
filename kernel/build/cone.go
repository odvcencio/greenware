package build

import (
	"errors"
	"fmt"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/mesh"
)

// ConeParams describes a cone or frustum centred on Centre along Axis.
// BottomRadius is at -Height/2; TopRadius (default 0) is at +Height/2.
type ConeParams struct {
	Centre       mesh.Vec3
	Axis         Axis
	Radius       float64 // bottom radius (> 0)
	TopRadius    float64 // top radius (>= 0; 0 makes a sharp apex)
	Height       float64
	Segments     int
	Caps         bool
}

// Cone builds a deterministic cone or frustum as one shell with outward
// winding, analytical side normals, and optional flat caps. Upgraded from
// Kiln's cone primitive using Greenware's revolve kernel.
func Cone(p ConeParams) (*mesh.Mesh, error) {
	if !(p.Radius > 0) || !(p.Height > 0) {
		return nil, errors.New("build: cone radius and height must be positive")
	}
	if p.TopRadius < 0 {
		return nil, fmt.Errorf("build: cone top_radius %g must be non-negative", p.TopRadius)
	}
	n := p.Segments
	if n < 3 {
		return nil, errors.New("build: cone needs at least 3 segments")
	}
	h2 := p.Height / 2.0
	dr := p.Radius - p.TopRadius
	slant := det.Sqrt(float64(dr*dr) + float64(p.Height*p.Height))
	nr := p.Height / slant
	ny := dr / slant

	rows := []revRow{
		{R: p.Radius, Y: -h2, NR: nr, NY: ny, V: 0, Share: -1},
		{R: p.TopRadius, Y: h2, NR: nr, NY: ny, V: 1, Share: -1},
	}
	rv, err := revolve(rows, n, [][2]int{{0, 1}})
	if err != nil {
		return nil, err
	}
	// When TopRadius == 0 (sharp cone apex), revolve collapses the pole normal to
	// (0,1,0) even though every sector has its own apex corner. Assign each
	// sector's true outward radial+axial slope normal so specular/shading at the
	// cone tip is accurate without flat-pole artifacts.
	if p.TopRadius == 0 {
		for i := 0; i < n; i++ {
			midTheta := float64((float64(i) + 0.5) * (6.283185307179586 / float64(n)))
			st, ct := det.Sin(midTheta), det.Cos(midTheta)
			apexN := mesh.Vec3{float64(nr * st), ny, float64(nr * ct)}
			// Locate the apex corner of sector i (row 1, interval i).
			rv.m.Corners[rv.corner(1, i)].Normal = apexN
		}
	}
	if p.Caps {
		addCap(rv, 0, p.Radius, false)
		if p.TopRadius > 0 {
			addCap(rv, 1, p.TopRadius, true)
		}
	}
	return place(rv.m, p.Axis, p.Centre), nil
}

// RetessellateCone reduces cone segments within maxError using the larger radius.
func RetessellateCone(p ConeParams, maxError float64) ConeParams {
	r := max(p.Radius, p.TopRadius)
	p.Segments = CircleSegments(r, p.Segments, maxError)
	return p
}
