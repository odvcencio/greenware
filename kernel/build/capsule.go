package build

import (
	"errors"
	"fmt"

	"m31labs.dev/greenware/kernel/mesh"
)

// CapsuleParams describes a hemisphere-capped cylinder centred on Centre along
// Axis. Height is the total tip-to-tip height (must be >= 2*Radius); when
// Height == 2*Radius the capsule reduces cleanly to a sphere of Radius.
type CapsuleParams struct {
	Centre   mesh.Vec3
	Axis     Axis
	Radius   float64
	Height   float64
	Segments int // longitude intervals around the axis (>= 3)
	Rings    int // latitude intervals per hemisphere (0 uses max(2, Segments/4))
}

// DefaultCapsuleRings returns the default per-hemisphere ring count.
func DefaultCapsuleRings(segments int) int {
	r := segments / 4
	if r < 2 {
		return 2
	}
	return r
}

// Capsule builds a watertight capsule as one closed shell with outward winding,
// analytical unit normals, and continuous seam UVs. Upgraded from Kiln's
// capsule primitive using Greenware's deterministic revolve kernel.
func Capsule(p CapsuleParams) (*mesh.Mesh, error) {
	if !(p.Radius > 0) || !(p.Height > 0) {
		return nil, errors.New("build: capsule radius and height must be positive")
	}
	if p.Height < float64(2*p.Radius)-1e-12 {
		return nil, fmt.Errorf("build: capsule height %g must be at least 2*radius (%g)", p.Height, float64(2*p.Radius))
	}
	n := p.Segments
	if n < 3 {
		return nil, errors.New("build: capsule needs at least 3 segments")
	}
	rings := p.Rings
	if rings == 0 {
		rings = DefaultCapsuleRings(n)
	}
	if rings < 2 {
		return nil, errors.New("build: capsule needs at least 2 hemisphere rings")
	}

	straight := p.Height - float64(2*p.Radius)
	if straight < 0 {
		straight = 0
	}
	halfS := straight / 2.0
	h2 := p.Height / 2.0

	var rows []revRow
	// Bottom hemisphere: from south pole (angle -pi/2) to equator (angle 0).
	for i := 0; i <= rings; i++ {
		if i == 0 {
			rows = append(rows, revRow{
				R: 0, Y: -halfS - p.Radius, NR: 0, NY: -1, V: 0, Share: -1,
			})
			continue
		}
		// step from rings down to 0: angle below equator = (pi/2) * (rings-i)/rings
		s, c := mesh.SinCosTurn(rings-i, 4*rings) // s = sin(theta), c = cos(theta)
		y := -halfS - float64(p.Radius*s)
		rows = append(rows, revRow{
			R: float64(p.Radius * c), Y: y,
			NR: c, NY: -s,
			V: (y + h2) / p.Height, Share: -1,
		})
	}
	// Top hemisphere: if straight > 0, start at equator +halfS; if straight == 0,
	// skip duplicate equator row so we don't emit zero-height triangles.
	startTop := 0
	if straight <= 1e-12 {
		startTop = 1
	}
	for i := startTop; i <= rings; i++ {
		if i == rings {
			rows = append(rows, revRow{
				R: 0, Y: halfS + p.Radius, NR: 0, NY: 1, V: 1, Share: -1,
			})
			continue
		}
		s, c := mesh.SinCosTurn(i, 4*rings)
		y := halfS + float64(p.Radius*s)
		rows = append(rows, revRow{
			R: float64(p.Radius * c), Y: y,
			NR: c, NY: s,
			V: (y + h2) / p.Height, Share: -1,
		})
	}

	bands := make([][2]int, 0, len(rows)-1)
	for i := 0; i+1 < len(rows); i++ {
		bands = append(bands, [2]int{i, i + 1})
	}
	rv, err := revolve(rows, n, bands)
	if err != nil {
		return nil, err
	}
	return place(rv.m, p.Axis, p.Centre), nil
}

// RetessellateCapsule reduces capsule segments and hemisphere rings within maxError.
func RetessellateCapsule(p CapsuleParams, maxError float64) CapsuleParams {
	if p.Rings == 0 {
		p.Rings = DefaultCapsuleRings(p.Segments)
	}
	p.Segments = CircleSegments(p.Radius, p.Segments, maxError)
	// Each hemisphere spans pi/2 (half of spanLat).
	p.Rings = Fewest(p.Radius, spanLat/2.0, p.Rings, 2, maxError)
	return p
}
