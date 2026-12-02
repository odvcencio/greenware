package compiler

import (
	"fmt"

	"m31labs.dev/greenware/resolve"
)

// The solid-modeling ticket class covers assets that use deterministic
// implicit solids (`sdf`), CSG booleans (`boolean`), rational NURBS surfaces
// (`nurbs_surface`), pinned external GLB imports (`mesh`), or Catmull-Clark
// subdivision (`subdivide`). Kept separate from the M2/helmet/athlete profiles
// so existing receipts remain bit-for-bit unchanged.
const (
	TicketSurfaceSolid = "surface_solid"
	TicketEncodeSolid  = "encode_solid"
)

const (
	maxSolidTris  = 32768
	maxSolidBytes = 2 << 20
)

var ticketTableSolid = []TicketClass{
	{TicketSurfaceSolid, 500_000, "level of an output with sdf, boolean, nurbs_surface, mesh or subdivide", "at most 32,768 stored triangles in the level"},
	{TicketEncodeSolid, 250_000, "level file of a solid-modeling output", "at most 4 embedded images and 2 MiB per file"},
}

// SolidTickets returns the solid-modeling profile's tickets.
func SolidTickets() []TicketClass { return append([]TicketClass(nil), ticketTableSolid...) }

func solidUnits(name string) (uint64, bool) {
	for _, t := range ticketTableSolid {
		if t.Name == name {
			return t.Units, true
		}
	}
	return 0, false
}

// usesSolidClass reports whether an output uses advanced solid-modeling shapes
// or Catmull-Clark subdivision.
func usesSolidClass(r *resolve.Resolved) bool {
	found := false
	defs := map[string]*resolve.Node{}
	for _, d := range r.Definitions {
		defs[d.Name] = d
	}
	var walk func(n *resolve.Node, depth int)
	walk = func(n *resolve.Node, depth int) {
		if n == nil || found || depth > maxExpandDepth {
			return
		}
		switch n.Kind {
		case "sdf", "boolean", "nurbs_surface", "mesh", "subdivide":
			found = true
			return
		case "instance":
			of, _ := n.Get("of")
			walk(defs[of.Str], depth+1)
		}
		for _, k := range n.Children {
			walk(k, depth+1)
		}
		for _, k := range n.Else {
			walk(k, depth+1)
		}
	}
	walk(r.Root, 0)
	for _, d := range r.Definitions {
		walk(d, 0)
	}
	return found
}

func solidClassBoundFiles(op *OutputProduct) *Refusal {
	for _, f := range op.Files {
		lv := f.Level
		if f.TrianglesStored > maxSolidTris {
			return &Refusal{
				Charge: Charge{Ticket: TicketSurfaceSolid, Output: op.Name, Level: &lv},
				Bound:  fmt.Sprintf("output %s level %d holds %d triangles; the class allows %d", op.Name, lv, f.TrianglesStored, maxSolidTris),
			}
		}
		if len(f.Images) > maxLargeImages {
			return &Refusal{
				Charge: Charge{Ticket: TicketEncodeSolid, Output: op.Name, Level: &lv},
				Bound:  fmt.Sprintf("%s embeds %d images; the class allows %d", f.Name, len(f.Images), maxLargeImages),
			}
		}
		if f.Size > maxSolidBytes {
			return &Refusal{
				Charge: Charge{Ticket: TicketEncodeSolid, Output: op.Name, Level: &lv},
				Bound:  fmt.Sprintf("%s is %d bytes; the class allows %d", f.Name, f.Size, maxSolidBytes),
			}
		}
	}
	return nil
}
