package tools

import (
	"fmt"
	"io"
	"os"

	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/socket"
)

const fingerprintUsage = "greenware fingerprint <file.glb> [--json]"

// PartFingerprint pairs a named GLB scene node occurrence with its v2 geometric descriptor.
type PartFingerprint struct {
	OccurrenceID string                  `json:"occurrence_id,omitempty"`
	Name         string                  `json:"name"`
	NodeIndex    int                     `json:"node_index"`
	Fingerprint  geom.FingerprintSummary `json:"fingerprint"`
}

// FingerprintReport combines the deterministic 64D geometric shape descriptor
// with topological manufacturability metrics and per-part descriptors of any GLB.
type FingerprintReport struct {
	Schema         string                       `json:"schema"`
	File           string                       `json:"file"`
	Bytes          int                          `json:"bytes"`
	Fingerprint    geom.FingerprintSummary      `json:"fingerprint"`
	Manufacturable mesh.ManufacturabilityReport `json:"manufacturable"`
	Parts          []PartFingerprint            `json:"parts,omitempty"`
}

// FingerprintCommand implements `greenware fingerprint`.
func FingerprintCommand(args []string, stdout, stderr io.Writer) int {
	p, err := parseArgs(args, flagSet{"json": false})
	if err != nil || len(p.pos) != 1 {
		if err == nil {
			err = fmt.Errorf("one GLB file is required")
		}
		return usageError(stderr, "fingerprint", fingerprintUsage, err)
	}
	data, err := os.ReadFile(p.pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "greenware fingerprint: %v\n", err)
		return ExitUsage
	}
	rep, err := AnalyzeGLBFingerprint(p.pos[0], data)
	if err != nil {
		fmt.Fprintf(stderr, "greenware fingerprint: %v\n", err)
		return ExitUsage
	}
	if p.has("json") {
		writeJSON(stdout, rep)
		return ExitOK
	}
	fmt.Fprintf(stdout, "fingerprint %s (%d bytes)\n", rep.File, rep.Bytes)
	fmt.Fprintf(stdout, "  triangles:  %d (watertight=%v, boundary_edges=%d, non_manifold=%d)\n",
		rep.Manufacturable.TriangleCount, rep.Manufacturable.Watertight,
		rep.Manufacturable.BoundaryEdges, rep.Manufacturable.NonManifoldEdges)
	fmt.Fprintf(stdout, "  size:       %.4fm x %.4fm x %.4fm (diag %.4fm)\n",
		rep.Fingerprint.Size[0], rep.Fingerprint.Size[1], rep.Fingerprint.Size[2], rep.Fingerprint.Diagonal)
	fmt.Fprintf(stdout, "  area/vol:   %.6f m^2 / %.6f m^3 (sockets=%d)\n",
		rep.Fingerprint.SurfaceAreaM2, rep.Fingerprint.VolumeM3, rep.Fingerprint.Sockets)
	return ExitOK
}

// AnalyzeGLBFingerprint decodes a GLB and returns its deterministic 64D
// geometric fingerprint and manufacturability report using the canonical
// active-scene traversal (preserving source normals, reflected winding,
// instances, and distinct shell IDs).
func AnalyzeGLBFingerprint(name string, data []byte) (*FingerprintReport, error) {
	doc, err := gltf.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	sc, err := build.ExtractGLBScene(doc, build.SceneExtractOptions{})
	if err != nil {
		return nil, fmt.Errorf("extract %s: %w", name, err)
	}
	socks, _ := socket.FromDocument(doc)
	km := sc.Mesh
	tris := make([]geom.Tri, 0, len(km.Tris))
	for _, t := range km.Tris {
		tris = append(tris, geom.Tri{
			km.Positions[km.Corners[t[0]].Pos],
			km.Positions[km.Corners[t[1]].Pos],
			km.Positions[km.Corners[t[2]].Pos],
		})
	}
	mfg := mesh.AnalyzeManufacturability(km)
	fp := geom.Fingerprint(tris, len(socks), mfg.Watertight)

	// Aggregate all material primitives belonging to the SAME structural node
	// occurrence (NodePath) before running per-part closure & fingerprinting so
	// closed multi-material parts stay watertight!
	type partGroup struct {
		occID   string
		name    string
		nodeIdx int
		tris    []geom.Tri
	}
	var groups []*partGroup
	byOcc := make(map[string]*partGroup, len(sc.Instances))
	for i, inst := range sc.Instances {
		if inst.TriCount <= 0 || inst.TriStart+inst.TriCount > len(tris) {
			continue
		}
		occ := inst.NodePath
		if occ == "" {
			occ = fmt.Sprintf("inst/%d", i)
		}
		g := byOcc[occ]
		if g == nil {
			g = &partGroup{occID: occ, name: inst.NodeName, nodeIdx: inst.NodeIndex}
			byOcc[occ] = g
			groups = append(groups, g)
		}
		g.tris = append(g.tris, tris[inst.TriStart:inst.TriStart+inst.TriCount]...)
	}

	var parts []PartFingerprint
	for _, g := range groups {
		ptris := g.tris
		// Compute per-part topological watertightness on this complete node occurrence.
		pm := &mesh.Mesh{
			Positions: make([]mesh.Vec3, 0, len(ptris)*3),
			Corners:   make([]mesh.Corner, 0, len(ptris)*3),
			Tris:      make([]mesh.Tri, 0, len(ptris)),
			Shell:     make([]int32, 0, len(ptris)),
		}
		for _, tr := range ptris {
			base := int32(len(pm.Positions))
			nrm := mesh.Normalize(mesh.Cross(mesh.Sub(tr[1], tr[0]), mesh.Sub(tr[2], tr[0])))
			pm.Positions = append(pm.Positions, tr[0], tr[1], tr[2])
			pm.Corners = append(pm.Corners,
				mesh.Corner{Pos: base, Normal: nrm},
				mesh.Corner{Pos: base + 1, Normal: nrm},
				mesh.Corner{Pos: base + 2, Normal: nrm},
			)
			pm.Tris = append(pm.Tris, mesh.Tri{base, base + 1, base + 2})
			pm.Shell = append(pm.Shell, 0)
		}
		pmfg := mesh.AnalyzeManufacturability(pm)
		parts = append(parts, PartFingerprint{
			OccurrenceID: g.occID,
			Name:         g.name,
			NodeIndex:    g.nodeIdx,
			Fingerprint:  geom.Fingerprint(ptris, 0, pmfg.Watertight),
		})
	}
	return &FingerprintReport{
		Schema:         geom.FingerprintSchemaV2,
		File:           name,
		Bytes:          len(data),
		Fingerprint:    fp,
		Manufacturable: mfg,
		Parts:          parts,
	}, nil
}
