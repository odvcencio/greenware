package accept

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/render"
	"m31labs.dev/greenware/units"
)

// Exit statuses of Command.
const (
	ExitPass        = 0
	ExitFail        = 1
	ExitUsage       = 2
	ExitUnavailable = 3
)

const usage = `usage:
  greenware accept <source.gw> <accept.gw> --glb-dir DIR [--json] [--lod0-error LEN] [--fail-dir DIR] [--geometry-only] [--project DIR]
  greenware accept <accept.gw> --glb FILE [--output NAME] [--lod N] [--lod0-error LEN] [--fail-dir DIR] [--json] [--project DIR]

Runs the acceptance file on decoded GLB files. With --glb, no .gw source is
required, so the same acceptance checks can validate models built by Blender,
Kiln, or any external generator. It compiles nothing.

  --glb-dir DIR      folder holding the GLB files (with <source.gw>)
  --glb FILE         single GLB file to check standalone (without <source.gw>)
  --output NAME      output name reported in standalone --glb mode (default: first declared output or "main")
  --lod N            LOD index reported in standalone --glb mode (default: 0)
  --fail-dir DIR     when any check fails, write a deterministic contact-sheet PNG into DIR
  --json             write the report as JSON on stdout
  --lod0-error LEN   level 0's lod_error, such as 2.99mm, when the GLB does not record it
  --geometry-only    read the source as greenware build --geometry-only does
  --project DIR      project root for the acceptance file's data imports
                     (default: the nearest greenware.mod above the file)

An acceptance file may import a data package, import "football/world@1" as
world, and read its fields in an expect (world.goal_post.inside_width). A stale
pin or a bad import or field is a diagnostic in the acceptance file and nothing
is evaluated.

exit status: 0 all pass, 1 any fail or refused, 2 usage, unreadable input or a
diagnostic in either file (including a data import or field), 3 none failed but some could not be measured (for example outline)
`

// Command implements `greenware accept`. It returns the exit status.
func Command(args []string, stdout, stderr io.Writer) int {
	var pos []string
	var glbDir, glbFile, lod0, projectRoot, outName, failDir string
	var asJSON, haveDir, haveGLB, geomOnly bool
	standaloneLOD := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func(name string) (string, bool) {
			if strings.HasPrefix(a, name+"=") {
				return a[len(name)+1:], true
			}
			if a == name && i+1 < len(args) {
				i++
				return args[i], true
			}
			return "", false
		}
		switch {
		case a == "--json":
			asJSON = true
		case a == "--geometry-only":
			geomOnly = true
		case a == "-h" || a == "--help":
			fmt.Fprint(stdout, usage)
			return ExitPass
		case a == "--glb-dir" || strings.HasPrefix(a, "--glb-dir="):
			v, ok := value("--glb-dir")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --glb-dir needs a folder\n\n%s", usage)
				return ExitUsage
			}
			glbDir, haveDir = v, true
		case a == "--glb" || strings.HasPrefix(a, "--glb="):
			v, ok := value("--glb")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --glb needs a file\n\n%s", usage)
				return ExitUsage
			}
			glbFile, haveGLB = v, true
		case a == "--output" || strings.HasPrefix(a, "--output="):
			v, ok := value("--output")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --output needs a name\n\n%s", usage)
				return ExitUsage
			}
			outName = v
		case a == "--lod" || strings.HasPrefix(a, "--lod="):
			v, ok := value("--lod")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --lod needs an integer\n\n%s", usage)
				return ExitUsage
			}
			if _, err := fmt.Sscanf(v, "%d", &standaloneLOD); err != nil || standaloneLOD < 0 {
				fmt.Fprintf(stderr, "greenware accept: --lod %q must be a nonnegative integer\n", v)
				return ExitUsage
			}
		case a == "--fail-dir" || strings.HasPrefix(a, "--fail-dir="):
			v, ok := value("--fail-dir")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --fail-dir needs a folder\n\n%s", usage)
				return ExitUsage
			}
			failDir = v
		case a == "--project" || strings.HasPrefix(a, "--project="):
			v, ok := value("--project")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --project needs a folder\n\n%s", usage)
				return ExitUsage
			}
			projectRoot = v
		case a == "--lod0-error" || strings.HasPrefix(a, "--lod0-error="):
			v, ok := value("--lod0-error")
			if !ok {
				fmt.Fprintf(stderr, "greenware accept: --lod0-error needs a length\n\n%s", usage)
				return ExitUsage
			}
			lod0 = v
		case strings.HasPrefix(a, "-") && a != "-":
			fmt.Fprintf(stderr, "greenware accept: unknown flag %s\n\n%s", a, usage)
			return ExitUsage
		default:
			pos = append(pos, a)
		}
	}
	if haveGLB && haveDir {
		fmt.Fprintf(stderr, "greenware accept: --glb and --glb-dir cannot be used together\n\n%s", usage)
		return ExitUsage
	}
	var srcPath, accPath string
	switch {
	case haveGLB && len(pos) == 1:
		accPath = pos[0]
	case haveDir && len(pos) == 2:
		srcPath, accPath = pos[0], pos[1]
	default:
		fmt.Fprint(stderr, usage)
		return ExitUsage
	}
	var lod0Err *float64
	if lod0 != "" {
		v, err := units.ParseNumber(lod0)
		if err != nil || v.Kind != units.KNumber || (!v.Pending && v.Dim != units.Length) {
			fmt.Fprintf(stderr, "greenware accept: --lod0-error %q is not a length\n", lod0)
			return ExitUsage
		}
		x := v.Num // a bare number is metres
		lod0Err = &x
	}

	var plan map[string][]stagedLevel
	if !haveGLB {
		srcText, ok := loadFile(srcPath, stderr)
		if !ok {
			return ExitUsage
		}
		srcAST, srcDiags := ast.LowerWith(lang.Parse(srcText), ast.Options{GeometryOnly: geomOnly})
		if srcAST.Broken || diag.HasErrors(srcDiags) {
			printDiags(stderr, srcPath, srcText, srcDiags)
			return ExitUsage
		}
		plan = stagedFiles(srcAST)
	}
	accText, ok := loadFile(accPath, stderr)
	if !ok {
		return ExitUsage
	}
	var proj *ast.Project
	if p, err := ast.OpenProject(accPath, projectRoot); err == nil {
		proj = p
	} else if projectRoot != "" {
		fmt.Fprintf(stderr, "greenware accept: %v\n", err)
		return ExitUsage
	}
	accAST, accDiags := ast.LowerWith(lang.Parse(accText), ast.Options{Project: proj})
	if accAST.Broken || diag.HasErrors(accDiags) {
		printDiags(stderr, accPath, accText, accDiags)
		return ExitUsage
	}
	data, dataDiags := LoadData(accAST)
	if len(dataDiags) == 0 {
		for _, acc := range accAST.Accepts {
			dataDiags = append(dataDiags, data.Check(acc)...)
		}
	}
	if diag.HasErrors(dataDiags) {
		printDiags(stderr, accPath, accText, dataDiags)
		return ExitUsage
	}
	if len(accAST.Accepts) == 0 {
		fmt.Fprintf(stderr, "greenware accept: %s has no accept block\n", accPath)
		return ExitUsage
	}

	refRoot, err := os.OpenRoot(filepath.Dir(accPath))
	if err != nil {
		fmt.Fprintf(stderr, "greenware accept: %v\n", err)
		return ExitUsage
	}
	defer refRoot.Close()
	refs := &outlineRefs{fs: refRoot.FS(), loaded: make(map[string]outlineInput)}
	var reports []*Report
	exit := ExitPass
	for _, acc := range accAST.Accepts {
		var inputs Inputs
		if haveGLB {
			inputs = loadStandaloneInput(acc, glbFile, outName, standaloneLOD, lod0Err)
		} else {
			inputs = loadInputs(acc, plan, glbDir, lod0Err)
		}
		rep, ds := runWithReferences(acc, inputs, data, refs)
		if failDir != "" {
			attachFailureRenders(rep, inputs, failDir)
		}
		reports = append(reports, rep)
		if !asJSON {
			writeText(stdout, rep)
		}
		printDiags(stderr, accPath, accText, ds)
		switch c := rep.ExitCode(); {
		case c == ExitFail:
			exit = ExitFail
		case c == ExitUnavailable && exit == ExitPass:
			exit = ExitUnavailable
		}
	}
	if asJSON {
		var b []byte
		var err error
		if len(reports) == 1 {
			b, err = reports[0].JSON()
		} else {
			b, err = json.MarshalIndent(reports, "", "  ")
			b = append(b, '\n')
		}
		if err != nil {
			fmt.Fprintf(stderr, "greenware accept: %v\n", err)
			return ExitUsage
		}
		stdout.Write(b)
	}
	return exit
}

func loadFile(path string, stderr io.Writer) ([]byte, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "greenware accept: %v\n", err)
		return nil, false
	}
	return b, true
}

// stagedLevel is one GLB the source says it writes.
type stagedLevel struct {
	lod      int
	file     string
	maxError float64 // metres; meaningful for lod > 0
	known    bool
	distance float64
}

// stagedFiles lists, for each output of the source, the GLB file names its
// levels are written to: the declared file for level 0, and for `lods = files`
// the same name with `-lod<N>` before the extension.
func stagedFiles(f *ast.File) map[string][]stagedLevel {
	lengthScale := 1.0
	if f.Asset != nil {
		if s := ast.FindSetting(f.Asset.Settings, "length"); s != nil {
			if n, ok := s.Value.(*ast.Name); ok {
				if sc, ok := units.LengthUnit(n.Name); ok {
					lengthScale = sc
				}
			}
		}
	}
	lengthOf := func(s *ast.Setting) (float64, bool) {
		if s == nil {
			return 0, false
		}
		if n, ok := s.Value.(*ast.NumberLit); ok && n.Value.Kind == units.KNumber {
			if n.Value.Pending {
				return float64(n.Value.Num * lengthScale), true
			}
			if n.Value.Dim == units.Length {
				return n.Value.Num, true
			}
		}
		return 0, false
	}
	plan := map[string][]stagedLevel{}
	for _, o := range f.Outputs {
		fileSet := ast.FindSetting(o.Settings, "file")
		lit, ok := (*ast.StringLit)(nil), false
		if fileSet != nil {
			lit, ok = fileSet.Value.(*ast.StringLit)
		}
		if !ok {
			continue
		}
		levels := []stagedLevel{{lod: 0, file: lit.Value}}
		// `lods` defaults to files (language reference 6.5).
		files := true
		if s := ast.FindSetting(o.Settings, "lods"); s != nil {
			n, ok := s.Value.(*ast.Name)
			files = ok && n.Name == "files"
		}
		if files {
			ext := filepath.Ext(lit.Value)
			stem := strings.TrimSuffix(lit.Value, ext)
			lods := append([]*ast.Lod(nil), f.Lods...)
			sort.Slice(lods, func(i, j int) bool { return lods[i].Level < lods[j].Level })
			for _, l := range lods {
				sl := stagedLevel{lod: l.Level, file: fmt.Sprintf("%s-lod%d%s", stem, l.Level, ext)}
				sl.maxError, sl.known = lengthOf(ast.FindSetting(l.Settings, "max_error"))
				sl.distance, _ = lengthOf(ast.FindSetting(l.Settings, "distance"))
				levels = append(levels, sl)
			}
		}
		plan[o.Name.Name] = levels
	}
	return plan
}

// MakeProduct constructs an acceptance Product from a compiled or decoded GLB
// with consistent level-0 measured lod_error decoding (matching standalone CLI
// acceptance) and declared higher-LOD max_error propagation.
func MakeProduct(file string, doc *gltf.Document, level int, declaredMaxError float64) Product {
	p := Product{File: file, Doc: doc}
	if level == 0 {
		if e, ok := recordedLODError(doc); ok {
			p.LODError = e
		} else {
			p.LODErrorUnknown = true
		}
		return p
	}
	if declaredMaxError > 0 {
		p.LODError = declaredMaxError
		return p
	}
	if e, ok := recordedLODError(doc); ok {
		p.LODError = e
	} else {
		p.LODErrorUnknown = true
	}
	return p
}

// MakeProductFromBytes decodes GLB bytes into an acceptance Product, ALWAYS
// retaining decode failures in Product.Problem instead of dropping the product
// from the evaluation matrix.
func MakeProductFromBytes(file string, glb []byte, level int, declaredMaxError float64) Product {
	doc, err := gltf.Decode(glb)
	if err != nil {
		return Product{
			File:            file,
			Problem:         fmt.Sprintf("decode glb %s: %v", file, err),
			LODErrorUnknown: true,
		}
	}
	return MakeProduct(file, doc, level, declaredMaxError)
}

// EvaluateGLBBytes evaluates an `.accept.gw` contract file directly against
// in-memory GLB bytes without spawning subprocesses or writing temporary files.
// Aggregates EVERY accept block's Levels and Totals into one Report.
func EvaluateGLBBytes(acceptPath string, glb []byte, outName string, lod int) (*Report, int, error) {
	doc, err := gltf.Decode(glb)
	if err != nil {
		return nil, ExitUsage, fmt.Errorf("decode glb: %w", err)
	}
	p := MakeProduct(outName+".glb", doc, lod, 0)
	return EvaluateGLBSet(acceptPath, Inputs{Key{outName, lod}: p}, outName)
}

// EvaluateGLBSet evaluates ALL accept blocks in acceptPath against a full map
// of compiled outputs and LODs (supporting `outputs = all` honestly), combining
// every block's Levels and Totals into one authoritative Report.
func EvaluateGLBSet(acceptPath string, supplied Inputs, defaultOut string) (*Report, int, error) {
	accText, err := os.ReadFile(acceptPath)
	if err != nil {
		return nil, ExitUsage, err
	}
	return EvaluateGLBSetWithText(acceptPath, accText, supplied, defaultOut)
}

// EvaluateGLBSetWithText evaluates the exact contract bytes accText (located at
// acceptPath for relative data/reference resolution) against supplied outputs.
// Never passes an empty product set or an ambiguous unnamed standalone GLB.
func EvaluateGLBSetWithText(acceptPath string, accText []byte, supplied Inputs, defaultOut string) (*Report, int, error) {
	if len(supplied) == 0 {
		return nil, ExitFail, fmt.Errorf("no decoded products supplied for acceptance evaluation of %s", acceptPath)
	}
	var proj *ast.Project
	if p, perr := ast.OpenProject(acceptPath, ""); perr == nil {
		proj = p
	}
	accAST, accDiags := ast.LowerWith(lang.Parse(accText), ast.Options{Project: proj})
	if accAST == nil || accAST.Broken || diag.HasErrors(accDiags) {
		return nil, ExitUsage, fmt.Errorf("accept parse/lower failed for %s", acceptPath)
	}
	data, dataDiags := LoadData(accAST)
	if len(dataDiags) == 0 {
		for _, acc := range accAST.Accepts {
			dataDiags = append(dataDiags, data.Check(acc)...)
		}
	}
	if diag.HasErrors(dataDiags) {
		return nil, ExitUsage, fmt.Errorf("accept data load failed for %s", acceptPath)
	}
	if len(accAST.Accepts) == 0 {
		return nil, ExitUsage, fmt.Errorf("%s has no accept block", acceptPath)
	}
	refRoot, err := os.OpenRoot(filepath.Dir(acceptPath))
	if err != nil {
		return nil, ExitUsage, err
	}
	defer refRoot.Close()
	refs := &outlineRefs{fs: refRoot.FS(), loaded: make(map[string]outlineInput)}

	// Reject ambiguous unnamed standalone input (at any LOD) whenever the
	// contract declares multiple accept blocks or explicitly requests multiple outputs.
	var unnamedKey *Key
	for k := range supplied {
		if k.Output == "" {
			kk := k
			unnamedKey = &kk
			break
		}
	}
	if unnamedKey != nil && defaultOut == "" {
		if len(supplied) != 1 || len(accAST.Accepts) > 1 {
			return nil, ExitUsage, fmt.Errorf("ambiguous unnamed standalone GLB for %s (%d accept blocks, %d inputs require named outputs)", acceptPath, len(accAST.Accepts), len(supplied))
		}
		reqNames := selectOutputs(accAST.Accepts[0], nil)
		wantsAll := false
		if s := ast.FindSetting(accAST.Accepts[0].Settings, "outputs"); s != nil {
			if nm, ok := s.Value.(*ast.Name); ok && nm.Name == "all" {
				wantsAll = true
			}
		}
		if len(reqNames) > 1 || wantsAll {
			return nil, ExitUsage, fmt.Errorf("ambiguous unnamed standalone GLB for %s (contract requires explicit named outputs)", acceptPath)
		}
	}

	var combined *Report
	exit := ExitPass
	for _, acc := range accAST.Accepts {
		inputs := supplied
		if unnamedKey != nil && len(supplied) == 1 && defaultOut == "" {
			p := supplied[*unnamedKey]
			name := "main"
			if names := selectOutputs(acc, nil); len(names) > 0 {
				name = names[0]
			}
			if p.File == "" {
				p.File = name + ".glb"
			}
			inputs = Inputs{Key{name, unnamedKey.LOD}: p}
		}
		rep, _ := runWithReferences(acc, inputs, data, refs)
		if len(rep.Levels) == 0 {
			rep.Levels = append(rep.Levels, LevelReport{
				Block:   acc.Name.Name,
				Problem: "acceptance block evaluated zero product levels",
				Expects: []ExpectReport{},
			})
			rep.tally()
		}
		if combined == nil {
			combined = rep
		} else {
			combined.Levels = append(combined.Levels, rep.Levels...)
			combined.ReferenceInputs = mergeReferenceInputs(combined.ReferenceInputs, rep.ReferenceInputs)
			combined.tally()
		}
		switch c := rep.ExitCode(); {
		case c == ExitFail:
			exit = ExitFail
		case c == ExitUnavailable && exit == ExitPass:
			exit = ExitUnavailable
		}
	}
	if combined == nil || len(combined.Levels) == 0 {
		return combined, ExitFail, fmt.Errorf("acceptance evaluated zero product levels for %s", acceptPath)
	}
	return combined, exit, nil
}

func mergeReferenceInputs(a, b []ReferenceInput) []ReferenceInput {
	if len(b) == 0 {
		return a
	}
	seen := make(map[string]ReferenceInput, len(a)+len(b))
	for _, x := range a {
		seen[x.Path] = x
	}
	for _, x := range b {
		seen[x.Path] = x
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]ReferenceInput, 0, len(keys))
	for _, k := range keys {
		out = append(out, seen[k])
	}
	return out
}

// loadStandaloneInput decodes one GLB directly without a .gw source file.
func loadStandaloneInput(acc *ast.Accept, glbPath, outName string, lod int, lod0 *float64) Inputs {
	inputs := Inputs{}
	names := []string{outName}
	if outName == "" {
		names = selectOutputs(acc, nil)
		if len(names) == 0 {
			names = []string{"main"}
		} else {
			names = names[:1]
		}
	}
	name := names[0]
	p := Product{File: filepath.Base(glbPath)}
	b, err := os.ReadFile(glbPath)
	if err != nil {
		p.Problem = fmt.Sprintf("cannot read %s: %v", glbPath, err)
		inputs[Key{name, lod}] = p
		return inputs
	}
	doc, err := gltf.Decode(b)
	if err != nil {
		p.Problem = fmt.Sprintf("cannot decode %s: %v", glbPath, err)
		inputs[Key{name, lod}] = p
		return inputs
	}
	p.Doc = doc
	switch {
	case lod0 != nil && lod == 0:
		p.LODError = *lod0
	default:
		if e, ok := recordedLODError(doc); ok && lod == 0 {
			p.LODError = e
		} else {
			p.LODErrorUnknown = true
		}
	}
	inputs[Key{name, lod}] = p
	return inputs
}

func attachFailureRenders(rep *Report, inputs Inputs, failDir string) {
	if err := os.MkdirAll(failDir, 0o755); err != nil {
		return
	}
	for i := range rep.Levels {
		lr := &rep.Levels[i]
		failed := false
		for _, e := range lr.Expects {
			if e.Verdict == Fail || e.Verdict == Refused {
				failed = true
				break
			}
		}
		if !failed {
			continue
		}
		prod, ok := inputs[Key{lr.Output, lr.LOD}]
		if !ok || prod.Doc == nil {
			continue
		}
		res, err := render.RenderDocument(prod.Doc, render.Options{
			Width:       512,
			Height:      512,
			View:        render.ViewSheet,
			Mode:        render.ModeShaded,
			ShowSockets: true,
		})
		if err != nil {
			continue
		}
		outPath := filepath.Join(failDir, fmt.Sprintf("%s-%s-lod%d-fail.png", rep.Accept, lr.Output, lr.LOD))
		if err := os.WriteFile(outPath, res.PNG, 0o644); err == nil {
			lr.FailureImage = outPath
			lr.FailureImageSHA = res.SHA256
		}
	}
}

// loadInputs reads and decodes the GLB of every staged level of the outputs
// the acceptance file selects.
func loadInputs(acc *ast.Accept, plan map[string][]stagedLevel, dir string, lod0 *float64) Inputs {
	inputs := Inputs{}
	names := selectOutputs(acc, nil)
	if len(names) == 0 {
		for n := range plan {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	for _, name := range names {
		levels, ok := plan[name]
		if !ok {
			inputs[Key{name, 0}] = Product{Problem: fmt.Sprintf("the source declares no output %q", name)}
			continue
		}
		for _, l := range levels {
			p := Product{File: l.file, Distance: l.distance}
			b, err := os.ReadFile(filepath.Join(dir, l.file))
			if err != nil {
				p.Problem = fmt.Sprintf("cannot read %s: %v", l.file, err)
				inputs[Key{name, l.lod}] = p
				continue
			}
			doc, err := gltf.Decode(b)
			if err != nil {
				p.Problem = fmt.Sprintf("cannot decode %s: %v", l.file, err)
				inputs[Key{name, l.lod}] = p
				continue
			}
			p.Doc = doc
			switch {
			case l.lod > 0 && l.known:
				p.LODError = l.maxError
			case lod0 != nil && l.lod == 0:
				p.LODError = *lod0
			default:
				if e, ok := recordedLODError(doc); ok && l.lod == 0 {
					p.LODError = e
				} else {
					p.LODErrorUnknown = true
				}
			}
			inputs[Key{name, l.lod}] = p
		}
	}
	return inputs
}

// recordedLODError reads the level's lod_error (metres) from the GLB's
// top-level extras: {"greenware": {"lod_error": 0.00299}}. The spec says the
// compiler records the level-0 value but does not say where; this is the
// place this evaluator looks, and --lod0-error overrides it.
func recordedLODError(doc *gltf.Document) (float64, bool) {
	if len(doc.Extras) == 0 {
		return 0, false
	}
	var ex struct {
		Greenware struct {
			LODError *float64 `json:"lod_error"`
		} `json:"greenware"`
	}
	if json.Unmarshal(doc.Extras, &ex) != nil || ex.Greenware.LODError == nil {
		return 0, false
	}
	return *ex.Greenware.LODError, true
}

// writeText prints one line per expect, grouped by output and level.
func writeText(w io.Writer, r *Report) {
	fmt.Fprintf(w, "accept %s\n", r.Accept)
	for _, in := range r.Inputs {
		fmt.Fprintf(w, "input %s profile %s sha256 %s\n", in.Contract, in.Profile, in.SHA256)
	}
	for _, l := range r.Levels {
		head := fmt.Sprintf("output %s lod %d", l.Output, l.LOD)
		if l.File != "" {
			head += " (" + l.File + ")"
		}
		fmt.Fprintln(w, head)
		if l.Problem != "" {
			fmt.Fprintf(w, "  MISSING  %s\n", l.Problem)
			continue
		}
		for _, e := range l.Expects {
			fmt.Fprintf(w, "  %-11s %s\n", strings.ToUpper(string(e.Verdict)), e.Message)
			if e.Verdict != Pass {
				if e.Detail != "" {
					fmt.Fprintf(w, "              %s\n", e.Detail)
				}
				for _, m := range e.Measures {
					fmt.Fprintf(w, "              %s = %s\n", m.Name, m.Value)
				}
			}
		}
	}
	t := r.Totals
	fmt.Fprintf(w, "pass %d, fail %d, refused %d, unavailable %d, missing %d\n", t.Pass, t.Fail, t.Refused, t.Unavailable, t.Missing)
}

// printDiags writes diagnostics as `file:line:col: severity CODE: message`.
func printDiags(w io.Writer, path string, src []byte, ds []diag.Diagnostic) {
	sorted := append([]diag.Diagnostic(nil), ds...)
	diag.Sort(sorted)
	for _, d := range sorted {
		line, col := lineCol(src, d.Span.Start)
		fmt.Fprintf(w, "%s:%d:%d: %s %s: %s\n", path, line, col, d.Severity, d.Code, d.Message)
	}
}

func lineCol(src []byte, off int) (int, int) {
	if off > len(src) {
		off = len(src)
	}
	line, start := 1, 0
	for i := 0; i < off; i++ {
		if src[i] == '\n' {
			line++
			start = i + 1
		}
	}
	return line, off - start + 1
}
