package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/greenware/accept"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/resolve"
	"m31labs.dev/greenware/units"
)

// RepairSchemaV1 identifies the immutable witness-guided parametric repair proposal schema.
const RepairSchemaV1 = "greenware.repair/1"

// RepairParamSpec defines one human- or agent-authorized parameter search bound.
type RepairParamSpec struct {
	Name        string    `json:"name"`
	Min         *float64  `json:"min,omitempty"`
	Max         *float64  `json:"max,omitempty"`
	Step        float64   `json:"step,omitempty"`
	Unit        string    `json:"unit,omitempty"`
	PriorValues []float64 `json:"prior_values,omitempty"`
}

// RepairProductCell reports one evaluated (output, LOD) cell in the acceptance matrix.
type RepairProductCell struct {
	Block       string `json:"block,omitempty"`
	Output      string `json:"output"`
	LOD         int    `json:"lod"`
	File        string `json:"file,omitempty"`
	GLBSHA256   string `json:"glb_sha256,omitempty"`
	FIRSHA256   string `json:"fir_sha256,omitempty"`
	Problem     string `json:"problem,omitempty"`
	Passed      int    `json:"passed"`
	Failed      int    `json:"failed"`
	Refused     int    `json:"refused"`
	Unavailable int    `json:"unavailable"`
}

// RepairRequest configures one deterministic witness-guided parametric repair search.
type RepairRequest struct {
	SourcePath          string              `json:"source_path"`
	SourceBytes         []byte              `json:"-"`
	AcceptPath          string              `json:"accept_path"`
	AcceptBytes         []byte              `json:"-"`
	ProjectDir          string              `json:"project_dir,omitempty"`
	TargetExpectationID string              `json:"target_expectation_id,omitempty"`
	Params              []RepairParamSpec   `json:"params,omitempty"`
	MaxCandidates       int                 `json:"max_candidates,omitempty"`
	Context             context.Context     `json:"-"`
	Cache               *compiler.MeshCache `json:"-"`
}

// RepairProposal is an immutable, digest-pinned repair candidate shared across
// Greenware CLI, MCP, Recall, and Kiln Studio.
type RepairProposal struct {
	Schema              string              `json:"schema"`
	Status              string              `json:"status"` // "found", "no_candidate_within_bounds", "already_passing", "refused"
	Reason              string              `json:"reason,omitempty"`
	TargetExpectationID string              `json:"target_expectation_id,omitempty"`
	TargetMessage       string              `json:"target_message,omitempty"`
	TargetOutput        string              `json:"target_output,omitempty"`
	TargetLOD           int                 `json:"target_lod"`
	ParamName           string              `json:"param_name,omitempty"`
	OldValue            float64             `json:"old_value"`
	NewValue            float64             `json:"new_value"`
	Delta               float64             `json:"delta"`
	Unit                string              `json:"unit,omitempty"`
	FormattedValue      string              `json:"formatted_value,omitempty"`
	FromPrecedent       bool                `json:"from_precedent,omitempty"`
	BaseSourceSHA       string              `json:"base_source_sha"`
	AcceptSHA           string              `json:"accept_sha"`
	DependencyDigest    string              `json:"dependency_digest"`
	CandidateSourceSHA  string              `json:"candidate_source_sha,omitempty"`
	CandidateSource     []byte              `json:"-"`
	Diff                string              `json:"diff,omitempty"`
	BeforeWitness       *accept.Witness     `json:"before_witness,omitempty"`
	AfterWitness        *accept.Witness     `json:"after_witness,omitempty"`
	BeforeTotals        accept.Totals       `json:"before_totals"`
	AfterTotals         accept.Totals       `json:"after_totals"`
	ProductMatrix       []RepairProductCell `json:"product_matrix,omitempty"`
	EvaluatedCandidates int                 `json:"evaluated_candidates"`
	RejectedRegressions int                 `json:"rejected_regressions"`
	BeforeReport        *accept.Report      `json:"-"`
	AfterReport         *accept.Report      `json:"-"`
}

// BuildAcceptInputs converts all compiled outputs and LODs from a compiler.Product
// into an accept.Inputs map, ALWAYS retaining GLB decode failures as failed
// products so no cell is silently dropped from acceptance evaluation.
func BuildAcceptInputs(prod *compiler.Product) (accept.Inputs, string, map[accept.Key][2]string) {
	inputs := accept.Inputs{}
	hashes := map[accept.Key][2]string{} // [glb_sha256, fir_sha256]
	defaultOut := ""
	if prod == nil {
		return inputs, "", hashes
	}
	for _, op := range prod.Outputs {
		if op == nil {
			continue
		}
		if defaultOut == "" {
			defaultOut = op.Name
		}
		for _, f := range op.Files {
			if f == nil {
				continue
			}
			k := accept.Key{Output: op.Name, LOD: f.Level}
			p := accept.MakeProductFromBytes(f.Name, f.GLB, f.Level, f.MaxError)
			if f.Distance != nil {
				p.Distance = *f.Distance
			}
			inputs[k] = p
			hashes[k] = [2]string{f.SHA256, op.FirSHA256}
		}
	}
	return inputs, defaultOut, hashes
}

// HashSourceClosure computes a strictly deterministic SHA-256 digest covering
// srcBytes, all transitive local `.gw` imports and referenced `mesh` files,
// acceptBytes, any acceptance data packages, and any acceptance external
// reference files (e.g. outline masks and camera view JSONs).
func HashSourceClosure(srcPath string, srcBytes []byte, projectDir string, acceptPath string, acceptBytes []byte, rep *accept.Report) string {
	h := sha256.New()
	fmt.Fprintf(h, "greenware.closure/1\nsrc:%s\n", SHA256Hex(srcBytes))
	if len(acceptBytes) > 0 {
		fmt.Fprintf(h, "accept:%s\n", SHA256Hex(acceptBytes))
	} else if acceptPath != "" {
		if b, err := os.ReadFile(acceptPath); err == nil {
			fmt.Fprintf(h, "accept:%s\n", SHA256Hex(b))
		} else {
			fmt.Fprintf(h, "accept_err:%s\n", err.Error())
		}
	}

	// Recursively walk transitive local imports and mesh files in deterministic order.
	visited := map[string]bool{}
	var walkFile func(path string, content []byte)
	walkFile = func(path string, content []byte) {
		canon := path
		if c, err := CanonicalTarget(path); err == nil {
			canon = c
		}
		if visited[canon] {
			return
		}
		visited[canon] = true

		dir := filepath.Dir(path)
		var proj *ast.Project
		if p, perr := ast.OpenProject(path, projectDir); perr == nil {
			proj = p
		}
		f, _ := ast.LowerWith(lang.Parse(content), ast.Options{Project: proj})
		if f == nil {
			return
		}

		// Collect and sort local imports.
		impPaths := make([]string, 0, len(f.Imports))
		for _, imp := range f.Imports {
			if imp == nil || imp.Path == "" {
				continue
			}
			if strings.HasPrefix(imp.Path, "std/") || strings.HasPrefix(imp.Path, "data/") {
				continue
			}
			impPaths = append(impPaths, imp.Path)
		}
		sort.Strings(impPaths)
		for _, raw := range impPaths {
			var target string
			var b []byte
			var rerr error
			cands := []string{raw}
			if !strings.HasSuffix(raw, ".gw") {
				cands = append(cands, raw+".gw")
			}
			for _, cand := range cands {
				p := cand
				if !filepath.IsAbs(p) {
					p = filepath.Join(dir, cand)
				}
				if data, err := os.ReadFile(p); err == nil {
					target, b, rerr = p, data, nil
					break
				} else {
					rerr = err
				}
				if projectDir != "" && !filepath.IsAbs(cand) {
					p2 := filepath.Join(projectDir, cand)
					if data, err := os.ReadFile(p2); err == nil {
						target, b, rerr = p2, data, nil
						break
					}
				}
			}
			if rerr == nil && target != "" {
				fmt.Fprintf(h, "imp:%s:%s\n", raw, SHA256Hex(b))
				walkFile(target, b)
			} else {
				fmt.Fprintf(h, "imp_err:%s:%v\n", raw, rerr)
			}
		}

		// Collect and sort external mesh asset paths declared in the AST.
		var meshPaths []string
		var walkItems func(items []ast.Item)
		walkItems = func(items []ast.Item) {
			for _, it := range items {
				switch n := it.(type) {
				case *ast.Shape:
					if n.Kind == "mesh" {
						if s := ast.FindSetting(n.Settings, "file"); s != nil {
							if lit, ok := s.Value.(*ast.StringLit); ok && lit.Value != "" {
								meshPaths = append(meshPaths, lit.Value)
							}
						}
					}
					walkItems(n.Items)
				case *ast.Part:
					walkItems(n.Items)
				case *ast.Array:
					walkItems(n.Items)
				case *ast.Mirror:
					walkItems(n.Items)
				case *ast.When:
					walkItems(n.Then)
					walkItems(n.Else)
				}
			}
		}
		for _, p := range f.Parts {
			walkItems(p.Items)
		}
		sort.Strings(meshPaths)
		for _, raw := range meshPaths {
			target := raw
			if !filepath.IsAbs(target) {
				target = filepath.Join(dir, target)
			}
			if b, err := os.ReadFile(target); err == nil {
				fmt.Fprintf(h, "mesh:%s:%s\n", raw, SHA256Hex(b))
			} else {
				fmt.Fprintf(h, "mesh_err:%s:%s\n", raw, err.Error())
			}
		}
	}
	if srcPath != "" && len(srcBytes) > 0 {
		walkFile(srcPath, srcBytes)
	}

	// Include acceptance data inputs and external reference inputs (outline masks & cameras).
	if rep != nil {
		for _, di := range rep.Inputs {
			fmt.Fprintf(h, "data:%s:%s:%s\n", di.Contract, di.Profile, di.SHA256)
		}
		for _, ri := range rep.ReferenceInputs {
			fmt.Fprintf(h, "ref:%s:%s:%s:%s\n", ri.Path, ri.MaskSHA256, ri.ViewSHA256, ri.Error)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

type repairEvalResult struct {
	prod       *compiler.Product
	report     *accept.Report
	exitCode   int
	cellHashes map[accept.Key][2]string
	verdicts   map[string]accept.Verdict
	expects    map[string]accept.ExpectReport
	matrix     []RepairProductCell
	depDigest  string
}

func evaluateRepairCandidate(srcPath string, srcBytes []byte, projectDir, acceptPath string, acceptBytes []byte, ctx context.Context, cache *compiler.MeshCache) (*repairEvalResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var proj *ast.Project
	if srcPath != "" {
		if p, perr := ast.OpenProject(srcPath, projectDir); perr == nil {
			proj = p
		}
	}
	file, ldiags := ast.LowerWith(lang.Parse(srcBytes), ast.Options{Project: proj})
	if file == nil || file.Broken || diag.HasErrors(ldiags) {
		return nil, fmt.Errorf("compile parse/lower failed: %s", firstDiagMsg(ldiags))
	}
	prod, _, cdiags := compiler.BuildWith(file, "", compiler.Options{
		Cache:   cache,
		Context: ctx,
	})
	if prod == nil || diag.HasErrors(cdiags) {
		return nil, fmt.Errorf("compile failed: %s", firstDiagMsg(cdiags))
	}
	inputs, defaultOut, cellHashes := BuildAcceptInputs(prod)
	rep, exitCode, err := accept.EvaluateGLBSetWithText(acceptPath, acceptBytes, inputs, defaultOut)
	if err != nil {
		return nil, fmt.Errorf("acceptance evaluation failed: %w", err)
	}
	verdicts := make(map[string]accept.Verdict, 16)
	expects := make(map[string]accept.ExpectReport, 16)
	matrix := make([]RepairProductCell, 0, len(rep.Levels))
	for _, lr := range rep.Levels {
		h := cellHashes[accept.Key{Output: lr.Output, LOD: lr.LOD}]
		cell := RepairProductCell{
			Block:     lr.Block,
			Output:    lr.Output,
			LOD:       lr.LOD,
			File:      lr.File,
			GLBSHA256: h[0],
			FIRSHA256: h[1],
			Problem:   lr.Problem,
		}
		for _, er := range lr.Expects {
			verdicts[er.ID] = er.Verdict
			expects[er.ID] = er
			switch er.Verdict {
			case accept.Pass:
				cell.Passed++
			case accept.Fail:
				cell.Failed++
			case accept.Refused:
				cell.Refused++
			case accept.Unavailable:
				cell.Unavailable++
			}
		}
		matrix = append(matrix, cell)
	}
	depDigest := HashSourceClosure(srcPath, srcBytes, projectDir, acceptPath, acceptBytes, rep)
	return &repairEvalResult{
		prod:       prod,
		report:     rep,
		exitCode:   exitCode,
		cellHashes: cellHashes,
		verdicts:   verdicts,
		expects:    expects,
		matrix:     matrix,
		depDigest:  depDigest,
	}, nil
}

func firstDiagMsg(ds []diag.Diagnostic) string {
	for _, d := range ds {
		if d.Severity == diag.Error {
			return d.Message
		}
	}
	if len(ds) > 0 {
		return ds[0].Message
	}
	return "unknown error"
}

type paramDeclMeta struct {
	name      string
	curSI     float64
	loSI      float64
	hiSI      float64
	hasBounds bool
	dim       units.Dim
	unitStr   string
}

func inspectNumericParams(src []byte, resolved *resolve.Resolved) map[string]paramDeclMeta {
	out := map[string]paramDeclMeta{}
	if resolved == nil {
		return out
	}
	tree := lang.Parse(src)
	unitHints := map[string]string{}
	if tree != nil && !tree.HasErrors() {
		for _, ch := range tree.Root().Children() {
			if ch.Kind() == "param_decl" {
				nm := nodeIdent(ch.Field("name"))
				if def := ch.Field("default"); def != nil {
					unitHints[nm] = detectLiteralUnitSuffix(strings.TrimSpace(def.Text()))
				}
			}
		}
	}
	for _, p := range resolved.Params {
		if p.Value.Kind != units.KNumber {
			continue
		}
		meta := paramDeclMeta{
			name:    p.Name,
			curSI:   p.Value.Num,
			dim:     p.Value.Dim,
			unitStr: unitHints[p.Name],
		}
		if p.Lo.Kind == units.KNumber && p.Hi.Kind == units.KNumber && p.Hi.Num > p.Lo.Num {
			meta.loSI = p.Lo.Num
			meta.hiSI = p.Hi.Num
			meta.hasBounds = true
		}
		if meta.unitStr == "" {
			switch p.Value.Dim {
			case units.Length:
				meta.unitStr = "m"
			case units.Angle:
				meta.unitStr = "deg"
			}
		}
		out[p.Name] = meta
	}
	return out
}

func detectLiteralUnitSuffix(raw string) string {
	s := strings.TrimSpace(raw)
	for _, suf := range []string{"mm", "cm", "km", "in", "ft", "deg", "rad", "m"} {
		if strings.HasSuffix(s, suf) {
			numPart := strings.TrimSpace(strings.TrimSuffix(s, suf))
			if _, err := strconv.ParseFloat(numPart, 64); err == nil {
				return suf
			}
		}
	}
	return ""
}

func formatParamSIInUnit(valSI float64, unitStr string) string {
	switch unitStr {
	case "mm":
		return trimFloat(float64(valSI*1000.0), 4) + "mm"
	case "cm":
		return trimFloat(float64(valSI*100.0), 5) + "cm"
	case "in":
		return trimFloat(valSI/0.0254, 5) + "in"
	case "ft":
		return trimFloat(valSI/0.3048, 5) + "ft"
	case "m":
		return trimFloat(valSI, 6) + "m"
	case "deg":
		return trimFloat(float64(valSI*(180.0/math.Pi)), 4) + "deg"
	case "rad":
		return trimFloat(valSI, 6) + "rad"
	default:
		return trimFloat(valSI, 6)
	}
}

func trimFloat(v float64, prec int) string {
	if math.Abs(v) < 1e-12 {
		v = 0
	}
	s := strconv.FormatFloat(v, 'f', prec, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

// ProposeParametricRepair searches a deterministic finite grid over the
// authorized bounded parameter(s), ordered by smallest absolute edit size
// |delta| (with documented deterministic tie-breaks), returning the first
// surgical `.gw` candidate that makes the target failing expectation pass
// while preserving EVERY previously passing expectation across EVERY
// `(output, LOD)` cell of the pinned acceptance contract.
//
// This function is strictly pure with respect to disk: it never modifies
// SourcePath or AcceptPath.
func ProposeParametricRepair(req RepairRequest) (*RepairProposal, error) {
	srcBytes := req.SourceBytes
	if len(srcBytes) == 0 && req.SourcePath != "" {
		b, err := os.ReadFile(req.SourcePath)
		if err != nil {
			return &RepairProposal{
				Schema: RepairSchemaV1,
				Status: "refused",
				Reason: fmt.Sprintf("cannot read source %s: %v", req.SourcePath, err),
			}, nil
		}
		srcBytes = b
	}
	if len(srcBytes) == 0 {
		return &RepairProposal{
			Schema: RepairSchemaV1,
			Status: "refused",
			Reason: "empty source bytes",
		}, nil
	}
	accBytes := req.AcceptBytes
	if len(accBytes) == 0 && req.AcceptPath != "" {
		b, err := os.ReadFile(req.AcceptPath)
		if err != nil {
			return &RepairProposal{
				Schema:        RepairSchemaV1,
				Status:        "refused",
				Reason:        fmt.Sprintf("cannot read accept contract %s: %v", req.AcceptPath, err),
				BaseSourceSHA: SHA256Hex(srcBytes),
			}, nil
		}
		accBytes = b
	}
	if len(accBytes) == 0 {
		return &RepairProposal{
			Schema:        RepairSchemaV1,
			Status:        "refused",
			Reason:        "no acceptance contract supplied",
			BaseSourceSHA: SHA256Hex(srcBytes),
		}, nil
	}

	baseProp := &RepairProposal{
		Schema:        RepairSchemaV1,
		BaseSourceSHA: SHA256Hex(srcBytes),
		AcceptSHA:     SHA256Hex(accBytes),
	}

	baseEval, err := evaluateRepairCandidate(req.SourcePath, srcBytes, req.ProjectDir, req.AcceptPath, accBytes, req.Context, req.Cache)
	if err != nil {
		baseProp.Status = "refused"
		baseProp.Reason = err.Error()
		return baseProp, nil
	}
	baseProp.DependencyDigest = baseEval.depDigest
	baseProp.BeforeTotals = baseEval.report.Totals
	baseProp.ProductMatrix = baseEval.matrix
	baseProp.BeforeReport = baseEval.report

	// Refuse if any product level is missing/corrupt in the baseline.
	for _, cell := range baseEval.matrix {
		if cell.Problem != "" {
			baseProp.Status = "refused"
			baseProp.Reason = fmt.Sprintf("baseline product %s lod %d has problem: %s", cell.Output, cell.LOD, cell.Problem)
			return baseProp, nil
		}
	}

	// Select target expectation deterministically.
	var targetER *accept.ExpectReport
	var targetOut string
	var targetLOD int
	if req.TargetExpectationID != "" {
		for _, lr := range baseEval.report.Levels {
			for i := range lr.Expects {
				er := &lr.Expects[i]
				if er.ID == req.TargetExpectationID {
					cp := *er
					targetER = &cp
					targetOut = lr.Output
					targetLOD = lr.LOD
					break
				}
			}
			if targetER != nil {
				break
			}
		}
		if targetER == nil {
			baseProp.Status = "refused"
			baseProp.Reason = fmt.Sprintf("target expectation %q not found in contract evaluation", req.TargetExpectationID)
			return baseProp, nil
		}
	} else {
		// Prefer first failing expectation with a valid typed CAD witness; fall
		// back to first Fail/Refused/Unavailable expectation so refusals are reported honestly.
		var fallback *accept.ExpectReport
		var fbOut string
		var fbLOD int
		for _, lr := range baseEval.report.Levels {
			for i := range lr.Expects {
				er := &lr.Expects[i]
				if er.Verdict == accept.Fail && er.Witness != nil && er.Witness.Valid {
					cp := *er
					targetER = &cp
					targetOut = lr.Output
					targetLOD = lr.LOD
					break
				}
				if fallback == nil && er.Verdict != accept.Pass {
					cp := *er
					fallback = &cp
					fbOut = lr.Output
					fbLOD = lr.LOD
				}
			}
			if targetER != nil {
				break
			}
		}
		if targetER == nil {
			targetER = fallback
			targetOut = fbOut
			targetLOD = fbLOD
		}
	}

	if targetER == nil {
		baseProp.Status = "already_passing"
		baseProp.Reason = "all expectations in the acceptance contract already pass"
		baseProp.AfterTotals = baseEval.report.Totals
		baseProp.AfterReport = baseEval.report
		return baseProp, nil
	}

	baseProp.TargetExpectationID = targetER.ID
	baseProp.TargetMessage = targetER.Message
	baseProp.TargetOutput = targetOut
	baseProp.TargetLOD = targetLOD
	baseProp.BeforeWitness = targetER.Witness

	switch targetER.Verdict {
	case accept.Pass:
		baseProp.Status = "already_passing"
		baseProp.Reason = "target expectation already passes"
		baseProp.AfterWitness = targetER.Witness
		baseProp.AfterTotals = baseEval.report.Totals
		baseProp.AfterReport = baseEval.report
		return baseProp, nil
	case accept.Refused:
		baseProp.Status = "refused"
		baseProp.Reason = fmt.Sprintf("target expectation was refused (%s): cannot repair invalid geometry or missing node", targetER.Detail)
		return baseProp, nil
	case accept.Unavailable:
		baseProp.Status = "refused"
		baseProp.Reason = fmt.Sprintf("target expectation is unavailable (%s)", targetER.Detail)
		return baseProp, nil
	}

	// Collect all failing IDs that must pass:
	// - When TargetExpectationID is empty, require the target expectation's exact
	//   (block, span) to pass across EVERY (output, LOD) cell where it failed so
	//   multi-output / multi-LOD contracts are repaired consistently across all cells.
	// - When TargetExpectationID is explicitly given, require that exact ID to pass.
	requiredTargetIDs := []string{targetER.ID}
	if req.TargetExpectationID == "" {
		targetBlock := ""
		for _, lr := range baseEval.report.Levels {
			for _, er := range lr.Expects {
				if er.ID == targetER.ID {
					targetBlock = lr.Block
					break
				}
			}
			if targetBlock != "" {
				break
			}
		}
		seenID := map[string]bool{targetER.ID: true}
		for _, lr := range baseEval.report.Levels {
			if lr.Block != targetBlock {
				continue
			}
			for _, er := range lr.Expects {
				if er.Span == targetER.Span && er.Verdict == accept.Fail && !seenID[er.ID] {
					seenID[er.ID] = true
					requiredTargetIDs = append(requiredTargetIDs, er.ID)
				}
			}
		}
	}

	// Inspect numeric parameters from the first compiled output's resolved tree.
	var resolved *resolve.Resolved
	for _, op := range baseEval.prod.Outputs {
		if op != nil && op.Resolved != nil {
			resolved = op.Resolved
			break
		}
	}
	paramMeta := inspectNumericParams(srcBytes, resolved)

	// Normalize authorized parameter specs.
	specs := req.Params
	if len(specs) == 0 {
		names := make([]string, 0, len(paramMeta))
		for nm, pm := range paramMeta {
			if pm.hasBounds {
				names = append(names, nm)
			}
		}
		sort.Strings(names)
		for _, nm := range names {
			specs = append(specs, RepairParamSpec{Name: nm})
		}
	}
	if len(specs) == 0 {
		baseProp.Status = "refused"
		baseProp.Reason = "no bounded numeric parameters authorized or declared in .gw source"
		return baseProp, nil
	}

	type gridCandidate struct {
		paramName     string
		oldVal        float64
		newVal        float64
		delta         float64
		absDelta      float64
		unitStr       string
		fromPrecedent bool
	}
	var allCands []gridCandidate

	for _, sp := range specs {
		pm, ok := paramMeta[sp.Name]
		if !ok {
			baseProp.Status = "refused"
			baseProp.Reason = fmt.Sprintf("authorized parameter %q not found or not numeric in source", sp.Name)
			return baseProp, nil
		}
		lo, hi := pm.loSI, pm.hiSI
		hasLoHi := pm.hasBounds
		if sp.Min != nil {
			if !hasLoHi || *sp.Min > lo {
				lo = *sp.Min
			}
			if !hasLoHi {
				hasLoHi = sp.Max != nil
			}
		}
		if sp.Max != nil {
			if !hasLoHi || *sp.Max < hi {
				hi = *sp.Max
			}
			if !hasLoHi {
				hasLoHi = sp.Min != nil
			}
		}
		if !hasLoHi || !(hi > lo) || math.IsNaN(lo) || math.IsNaN(hi) || math.IsInf(lo, 0) || math.IsInf(hi, 0) {
			baseProp.Status = "refused"
			baseProp.Reason = fmt.Sprintf("parameter %q has invalid or unbounded range [%.6g, %.6g]", sp.Name, lo, hi)
			return baseProp, nil
		}
		unitStr := sp.Unit
		if unitStr == "" {
			unitStr = pm.unitStr
		}
		step := sp.Step
		if !(step > 0) || math.IsNaN(step) || math.IsInf(step, 0) {
			step = (hi - lo) / 40.0
		}
		if step < 1e-6 {
			step = 1e-6
		}

		seenQ := map[int64]int{} // quantized SI value (1e-9) -> index in local slice
		var local []gridCandidate
		addVal := func(v float64, fromPrior bool) {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return
			}
			if v < lo-1e-12 || v > hi+1e-12 {
				return
			}
			if v < lo {
				v = lo
			}
			if v > hi {
				v = hi
			}
			d := v - pm.curSI
			if math.Abs(d) < 1e-9 {
				return
			}
			q := int64(math.RoundToEven(float64(v * 1e9)))
			if idx, exists := seenQ[q]; exists {
				if fromPrior {
					local[idx].fromPrecedent = true
				}
				return
			}
			seenQ[q] = len(local)
			local = append(local, gridCandidate{
				paramName:     sp.Name,
				oldVal:        pm.curSI,
				newVal:        v,
				delta:         d,
				absDelta:      math.Abs(d),
				unitStr:       unitStr,
				fromPrecedent: fromPrior,
			})
		}

		// 1. Recall-seeded precedent values strictly within bounds.
		for _, pv := range sp.PriorValues {
			addVal(pv, true)
		}
		// 2. Finite outward grid steps from curSI plus exact bounds lo & hi.
		const maxStepsPerDir = 128
		for k := 1; k <= maxStepsPerDir; k++ {
			off := float64(float64(k) * step)
			up := pm.curSI + off
			dn := pm.curSI - off
			added := false
			if up <= hi+1e-12 {
				addVal(up, false)
				added = true
			}
			if dn >= lo-1e-12 {
				addVal(dn, false)
				added = true
			}
			if !added {
				break
			}
		}
		addVal(lo, false)
		addVal(hi, false)
		allCands = append(allCands, local...)
	}

	// Deterministic total order:
	//  1. Smallest absolute edit size |delta| (quantized to 1e-9 for amd64/arm64 parity)
	//  2. Recall verified precedent first on equal |delta|
	//  3. Positive delta before negative delta
	//  4. Lexicographic parameter name
	sort.Slice(allCands, func(i, j int) bool {
		a, b := allCands[i], allCands[j]
		qa := int64(math.RoundToEven(float64(a.absDelta * 1e9)))
		qb := int64(math.RoundToEven(float64(b.absDelta * 1e9)))
		if qa != qb {
			return qa < qb
		}
		if a.fromPrecedent != b.fromPrecedent {
			return a.fromPrecedent
		}
		if (a.delta > 0) != (b.delta > 0) {
			return a.delta > 0
		}
		return a.paramName < b.paramName
	})

	maxCand := req.MaxCandidates
	if maxCand <= 0 {
		maxCand = 64
	}
	if maxCand > 256 {
		maxCand = 256
	}
	if len(allCands) > maxCand {
		// Preserve closest Recall precedents even if beyond the first maxCand grid steps.
		kept := append([]gridCandidate(nil), allCands[:maxCand]...)
		for _, extra := range allCands[maxCand:] {
			if extra.fromPrecedent && len(kept) < maxCand+4 {
				kept = append(kept, extra)
			}
		}
		allCands = kept
	}

	// Evaluate candidates in strict smallest-delta order.
	for _, cand := range allCands {
		if req.Context != nil && req.Context.Err() != nil {
			baseProp.Status = "refused"
			baseProp.Reason = fmt.Sprintf("repair search cancelled: %v", req.Context.Err())
			return baseProp, req.Context.Err()
		}
		formatted := formatParamSIInUnit(cand.newVal, cand.unitStr)
		candSrc, _, err := ApplyEdits(srcBytes, []struct{ path, val string }{
			{path: "param." + cand.paramName, val: formatted},
		})
		if err != nil {
			continue
		}
		baseProp.EvaluatedCandidates++
		candEval, err := evaluateRepairCandidate(req.SourcePath, candSrc, req.ProjectDir, req.AcceptPath, accBytes, req.Context, req.Cache)
		if err != nil {
			continue
		}

		// Strict non-regression gate across ALL (output, LOD) cells and EVERY expectation:
		// 1. No missing or broken product cells, and no newly unavailable expectations.
		regressed := false
		if candEval.report.Totals.Missing > 0 || candEval.report.Totals.Unavailable > baseEval.report.Totals.Unavailable {
			regressed = true
		}
		if !regressed && len(candEval.matrix) < len(baseEval.matrix) {
			regressed = true
		}
		// 2. Every expectation that passed in baseline MUST still pass!
		if !regressed {
			for id, baseV := range baseEval.verdicts {
				if baseV == accept.Pass {
					if candV, ok := candEval.verdicts[id]; !ok || candV != accept.Pass {
						regressed = true
						break
					}
				}
			}
		}
		if regressed {
			baseProp.RejectedRegressions++
			continue
		}

		// 3. Target expectation MUST now pass across all required cells (with valid witness if witness-bearing).
		allTargetsPass := true
		for _, reqID := range requiredTargetIDs {
			ct, ok := candEval.expects[reqID]
			if !ok || ct.Verdict != accept.Pass {
				allTargetsPass = false
				break
			}
			if ct.Witness != nil && !ct.Witness.Valid {
				allTargetsPass = false
				break
			}
		}
		if !allTargetsPass {
			continue
		}
		candTarget := candEval.expects[targetER.ID]

		// Winner found!
		label := req.SourcePath
		if label == "" {
			label = "asset.gw"
		}
		baseProp.Status = "found"
		baseProp.ParamName = cand.paramName
		baseProp.OldValue = cand.oldVal
		baseProp.NewValue = cand.newVal
		baseProp.Delta = cand.delta
		baseProp.Unit = cand.unitStr
		baseProp.FormattedValue = formatted
		baseProp.FromPrecedent = cand.fromPrecedent
		baseProp.CandidateSource = candSrc
		baseProp.CandidateSourceSHA = SHA256Hex(candSrc)
		baseProp.Diff = unifiedDiff("a/"+filepath.Base(label), "b/"+filepath.Base(label), srcBytes, candSrc)
		baseProp.AfterWitness = candTarget.Witness
		baseProp.AfterTotals = candEval.report.Totals
		baseProp.ProductMatrix = candEval.matrix
		baseProp.AfterReport = candEval.report
		return baseProp, nil
	}

	baseProp.Status = "no_candidate_within_bounds"
	baseProp.Reason = fmt.Sprintf("evaluated %d candidate(s) (%d rejected for regressions); no bounded edit satisfied %q without breaking passing expectations",
		baseProp.EvaluatedCandidates, baseProp.RejectedRegressions, targetER.Message)
	return baseProp, nil
}

// VerifyAndApplyRepairFile checks that source, contract, and transitive
// dependencies (imports, meshes, reference images) have NOT drifted since
// proposal preview, then atomically commits exact candidateBytes via
// WriteFileChecked (holding both in-process mutex and cross-process OS lock).
func VerifyAndApplyRepairFile(srcPath, acceptPath, projectDir, baseSourceSHA, acceptSHA, depDigest string, candidateBytes []byte) (string, error) {
	if srcPath == "" || baseSourceSHA == "" || len(candidateBytes) == 0 {
		return "", fmt.Errorf("missing required repair apply parameters")
	}
	curSrc, err := os.ReadFile(srcPath)
	if err != nil {
		return "", &ConflictError{Path: srcPath, ExpectedSHA: baseSourceSHA, Reason: fmt.Sprintf("cannot read source: %v", err)}
	}
	actualSrcSHA := SHA256Hex(curSrc)
	if !strings.EqualFold(actualSrcSHA, baseSourceSHA) {
		return "", &ConflictError{Path: srcPath, ExpectedSHA: baseSourceSHA, ActualSHA: actualSrcSHA, Reason: "source changed since repair preview"}
	}
	var curAcc []byte
	if acceptPath != "" {
		b, aerr := os.ReadFile(acceptPath)
		if aerr != nil {
			return "", &ConflictError{Path: acceptPath, ExpectedSHA: acceptSHA, Reason: fmt.Sprintf("cannot read accept contract: %v", aerr)}
		}
		curAcc = b
		if acceptSHA != "" {
			actualAccSHA := SHA256Hex(curAcc)
			if !strings.EqualFold(actualAccSHA, acceptSHA) {
				return "", &ConflictError{Path: acceptPath, ExpectedSHA: acceptSHA, ActualSHA: actualAccSHA, Reason: "accept contract changed since repair preview"}
			}
		}
	}
	if depDigest != "" && acceptPath != "" {
		// Recompute current dependency closure (including imports, meshes, and outline refs).
		curEval, cerr := evaluateRepairCandidate(srcPath, curSrc, projectDir, acceptPath, curAcc, context.Background(), nil)
		if cerr != nil {
			return "", &ConflictError{Path: srcPath, ExpectedSHA: depDigest, Reason: fmt.Sprintf("baseline dependency verification failed: %v", cerr)}
		}
		if !strings.EqualFold(curEval.depDigest, depDigest) {
			return "", &ConflictError{Path: srcPath, ExpectedSHA: depDigest, ActualSHA: curEval.depDigest, Reason: "dependency or reference asset changed since repair preview"}
		}
	}
	return WriteFileChecked(srcPath, baseSourceSHA, candidateBytes)
}
