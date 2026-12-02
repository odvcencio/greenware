package tools

import (
	"fmt"
	"io"
	"os"

	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
)

const fingerprintUsage = "greenware fingerprint <file.glb> [--json]"

// FingerprintReport combines the deterministic 64D geometric shape descriptor
// with topological manufacturability metrics of any GLB.
type FingerprintReport struct {
	Schema          string                       `json:"schema"`
	File            string                       `json:"file"`
	Bytes           int                          `json:"bytes"`
	Fingerprint     geom.FingerprintSummary      `json:"fingerprint"`
	Manufacturable  mesh.ManufacturabilityReport `json:"manufacturable"`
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
// geometric fingerprint and manufacturability report.
func AnalyzeGLBFingerprint(name string, data []byte) (*FingerprintReport, error) {
	doc, err := gltf.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	tris, _, socks := extractGLBGeometry(doc, len(data))
	// Build a temporary kernel mesh from world-space triangles for manufacturability analysis.
	km := &mesh.Mesh{
		Positions: make([]mesh.Vec3, 0, len(tris)*3),
		Corners:   make([]mesh.Corner, 0, len(tris)*3),
		Tris:      make([]mesh.Tri, 0, len(tris)),
		Shell:     make([]int32, 0, len(tris)),
	}
	for _, tr := range tris {
		base := int32(len(km.Positions))
		fn := mesh.Cross(mesh.Sub(tr[1], tr[0]), mesh.Sub(tr[2], tr[0]))
		fl := mesh.Len(fn)
		if fl > 1e-12 {
			fn = mesh.Scale(fn, 1/fl)
		} else {
			fn = mesh.Vec3{0, 1, 0}
		}
		km.Positions = append(km.Positions, tr[0], tr[1], tr[2])
		km.Corners = append(km.Corners,
			mesh.Corner{Pos: base, Normal: fn},
			mesh.Corner{Pos: base + 1, Normal: fn},
			mesh.Corner{Pos: base + 2, Normal: fn},
		)
		km.Tris = append(km.Tris, mesh.Tri{base, base + 1, base + 2})
		km.Shell = append(km.Shell, 0)
	}
	mfg := mesh.AnalyzeManufacturability(km)
	fp := geom.Fingerprint(tris, len(socks), mfg.Watertight)
	return &FingerprintReport{
		Schema:         "greenware.fingerprint/1",
		File:           name,
		Bytes:          len(data),
		Fingerprint:    fp,
		Manufacturable: mfg,
	}, nil
}
