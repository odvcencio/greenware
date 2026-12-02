package tools

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
)

const editUsage = "greenware edit <file.gw> [--set <path>=<value>] [--insert <part>=<block>] [--delete <path>] [--import <path>=<alias>] [--write] [--dry-run] [--force] [--project DIR] [--json]"

// EditOp describes one requested structural edit.
type EditOp struct {
	Path   string `json:"path"`
	Value  string `json:"value"`
	Action string `json:"action"` // "replace" or "insert"
	Old    string `json:"old,omitempty"`
}

type editReport struct {
	Schema      string     `json:"schema"`
	Path        string     `json:"path"`
	OK          bool       `json:"ok"`
	Changed     bool       `json:"changed"`
	Written     bool       `json:"written"`
	Edits       []EditOp   `json:"edits"`
	Diff        string     `json:"diff,omitempty"`
	Diagnostics []diagItem `json:"diagnostics"`
}

type diagItem struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Message  string `json:"message"`
}

// Edit performs structure-preserving, comment-preserving edits on a .gw source
// file using tree-sitter byte spans.
//
// Supported target paths:
//   - param.<name>                       edits a param's default value expression
//   - let.<name>                         edits a top-level let's value expression
//   - asset.<field>                      edits or inserts a field in the asset block
//   - meta.<field>                       edits or inserts a field in meta
//   - budget.<field>                     edits or inserts a field in budget
//   - material.<name>.<field>            edits or inserts a field in a material block
//   - output.<name>.<field>              edits or inserts a field in an output block
//   - output.<name>.set.<param>          edits or inserts an override inside output set {}
//   - <part>/<subpart>/.../<target>.<field>  navigates parts, shapes, sockets, bevels, arrays
func Edit(args []string, stdout, stderr io.Writer) int {
	p, err := parseArgs(args, flagSet{
		"set":     true,
		"insert":  true,
		"delete":  true,
		"import":  true,
		"write":   false,
		"dry-run": false,
		"force":   false,
		"project": true,
		"json":    false,
	})
	totalOps := len(p.flags["set"]) + len(p.flags["insert"]) + len(p.flags["delete"]) + len(p.flags["import"])
	if err != nil || len(p.pos) != 1 || totalOps == 0 {
		if err == nil && len(p.pos) != 1 {
			err = fmt.Errorf("one .gw file is required")
		} else if err == nil {
			err = fmt.Errorf("at least one --set, --insert, --delete, or --import operation is required")
		}
		return usageError(stderr, "edit", editUsage, err)
	}
	filePath := p.pos[0]
	src, err := os.ReadFile(filePath)
	if err != nil {
		fmt.Fprintf(stderr, "greenware edit: %v\n", err)
		return ExitUsage
	}

	updated := append([]byte(nil), src...)
	var ops []EditOp
	failEdit := func(e error) int {
		if p.has("json") {
			writeJSON(stdout, editReport{
				Schema:      "greenware.edit/1",
				Path:        filePath,
				OK:          false,
				Edits:       []EditOp{},
				Diagnostics: []diagItem{{Code: diag.CodeUnknownField, Severity: "error", Message: e.Error()}},
			})
			return ExitFindings
		}
		fmt.Fprintf(stderr, "greenware edit: %v\n", e)
		return ExitFindings
	}

	for _, raw := range p.flags["import"] {
		ip, al, ok := strings.Cut(raw, "=")
		if !ok {
			return usageError(stderr, "edit", editUsage, fmt.Errorf("invalid --import %q: want path=alias", raw))
		}
		next, added, ierr := EnsureImport(updated, ip, al)
		if ierr != nil {
			return failEdit(ierr)
		}
		updated = next
		if added {
			ops = append(ops, EditOp{Path: "import." + strings.TrimSpace(al), Value: strings.TrimSpace(ip), Action: "insert"})
		}
	}

	var sets []struct{ path, val string }
	for _, raw := range p.flags["set"] {
		lhs, rhs, ok := strings.Cut(raw, "=")
		lhs, rhs = strings.TrimSpace(lhs), strings.TrimSpace(rhs)
		if !ok || lhs == "" || rhs == "" {
			return usageError(stderr, "edit", editUsage, fmt.Errorf("invalid --set %q: want path=value", raw))
		}
		sets = append(sets, struct{ path, val string }{lhs, rhs})
	}
	if len(sets) > 0 {
		next, setOps, serr := ApplyEdits(updated, sets)
		if serr != nil {
			return failEdit(serr)
		}
		updated = next
		ops = append(ops, setOps...)
	}

	for _, raw := range p.flags["insert"] {
		parent, block, ok := strings.Cut(raw, "=")
		parent, block = strings.TrimSpace(parent), strings.TrimSpace(block)
		if !ok || parent == "" || block == "" {
			return usageError(stderr, "edit", editUsage, fmt.Errorf("invalid --insert %q: want part=block", raw))
		}
		next, ierr := InsertBlock(updated, parent, block)
		if ierr != nil {
			return failEdit(ierr)
		}
		updated = next
		ops = append(ops, EditOp{Path: parent, Value: block, Action: "insert"})
	}

	for _, delPath := range p.flags["delete"] {
		delPath = strings.TrimSpace(delPath)
		if delPath == "" {
			return usageError(stderr, "edit", editUsage, fmt.Errorf("empty --delete path"))
		}
		next, derr := DeleteBlock(updated, delPath)
		if derr != nil {
			return failEdit(derr)
		}
		updated = next
		ops = append(ops, EditOp{Path: delPath, Action: "delete"})
	}

	// Validate edited source through the front end before committing.
	u := LoadBytes(filePath, p.get("project"), updated)
	var ditems []diagItem
	sorted := append([]diag.Diagnostic(nil), u.Diags...)
	diag.Sort(sorted)
	for _, d := range sorted {
		l, c := u.Loc(d.Span.Start)
		ditems = append(ditems, diagItem{Code: d.Code, Severity: d.Severity.String(), Line: l, Column: c, Message: d.Message})
	}
	if ditems == nil {
		ditems = []diagItem{}
	}
	hasErr := diag.HasErrors(u.Diags)
	changed := !bytes.Equal(src, updated)
	diffText := unifiedDiff(filePath, filePath, src, updated)

	written := false
	if p.has("write") && !p.has("dry-run") && (!hasErr || p.has("force")) && changed {
		if _, err := WriteFileChecked(filePath, SHA256Hex(src), updated); err != nil {
			fmt.Fprintf(stderr, "greenware edit: %v\n", err)
			if _, isConf := IsConflict(err); isConf {
				return ExitFindings
			}
			return ExitUsage
		}
		written = true
	}

	rep := editReport{
		Schema:      "greenware.edit/1",
		Path:        filePath,
		OK:          !hasErr,
		Changed:     changed,
		Written:     written,
		Edits:       ops,
		Diff:        diffText,
		Diagnostics: ditems,
	}
	if p.has("json") {
		writeJSON(stdout, rep)
		if hasErr && !p.has("force") {
			return ExitFindings
		}
		return ExitOK
	}
	if diffText != "" {
		fmt.Fprint(stdout, diffText)
	}
	for _, d := range ditems {
		fmt.Fprintf(stderr, "%s:%d:%d: %s %s: %s\n", filePath, d.Line, d.Column, d.Severity, d.Code, d.Message)
	}
	if hasErr && !p.has("force") {
		return ExitFindings
	}
	return ExitOK
}

type bytePatch struct {
	start int
	end   int
	text  string
}

// ApplyEdits applies a sequence of structural --set operations to src,
// preserving comments and formatting outside the touched spans.
func ApplyEdits(src []byte, edits []struct{ path, val string }) ([]byte, []EditOp, error) {
	cur := append([]byte(nil), src...)
	ops := make([]EditOp, 0, len(edits))
	for _, ed := range edits {
		tree := lang.Parse(cur)
		if tree.HasErrors() {
			return nil, nil, fmt.Errorf("source has syntax errors before edit %q", ed.path)
		}
		patch, op, err := resolveEditPatch(tree.Root(), cur, ed.path, ed.val)
		if err != nil {
			return nil, nil, err
		}
		next := make([]byte, 0, len(cur)-(patch.end-patch.start)+len(patch.text))
		next = append(next, cur[:patch.start]...)
		next = append(next, patch.text...)
		next = append(next, cur[patch.end:]...)
		cur = next
		ops = append(ops, op)
	}
	return cur, ops, nil
}

func resolveEditPatch(root *lang.Node, src []byte, path, val string) (bytePatch, EditOp, error) {
	// Normalize slashes and dots: "part/sub/shape.field" or "param.height" or "material.paint.roughness"
	if strings.HasPrefix(path, "param.") {
		name := strings.TrimPrefix(path, "param.")
		for _, ch := range root.Children() {
			if ch.Kind() == "param_decl" && nodeIdent(ch.Field("name")) == name {
				def := ch.Field("default")
				if def == nil {
					return bytePatch{}, EditOp{}, fmt.Errorf("param %q has no default expression", name)
				}
				return bytePatch{start: def.Span().Start, end: def.Span().End, text: val},
					EditOp{Path: path, Value: val, Action: "replace", Old: def.Text()}, nil
			}
		}
		return bytePatch{}, EditOp{}, fmt.Errorf("param %q not found", name)
	}
	if strings.HasPrefix(path, "let.") {
		name := strings.TrimPrefix(path, "let.")
		for _, ch := range root.Children() {
			if ch.Kind() == "let_decl" && nodeIdent(ch.Field("name")) == name {
				v := ch.Field("value")
				if v == nil {
					return bytePatch{}, EditOp{}, fmt.Errorf("let %q has no value", name)
				}
				return bytePatch{start: v.Span().Start, end: v.Span().End, text: val},
					EditOp{Path: path, Value: val, Action: "replace", Old: v.Text()}, nil
			}
		}
		return bytePatch{}, EditOp{}, fmt.Errorf("let %q not found", name)
	}

	// Split into container path + field name.
	var segs []string
	var fieldName string
	if strings.Contains(path, "/") {
		slashParts := strings.Split(path, "/")
		last := slashParts[len(slashParts)-1]
		containerLast, fld, ok := strings.Cut(last, ".")
		if !ok || fld == "" {
			return bytePatch{}, EditOp{}, fmt.Errorf("path %q must end with .<field>", path)
		}
		segs = append(slashParts[:len(slashParts)-1], containerLast)
		fieldName = fld
	} else {
		dotParts := strings.Split(path, ".")
		if len(dotParts) < 2 {
			return bytePatch{}, EditOp{}, fmt.Errorf("path %q must have at least <block>.<field>", path)
		}
		segs = dotParts[:len(dotParts)-1]
		fieldName = dotParts[len(dotParts)-1]
	}

	targetBody, err := findTargetBody(root, segs)
	if err != nil {
		return bytePatch{}, EditOp{}, fmt.Errorf("edit %q: %w", path, err)
	}

	// Look for existing setting with name == fieldName in targetBody.
	for _, ch := range targetBody.Children() {
		if ch.Kind() == "setting" && ch.Field("name") != nil && ch.Field("name").Text() == fieldName {
			v := ch.Field("value")
			if v == nil {
				continue
			}
			return bytePatch{start: v.Span().Start, end: v.Span().End, text: val},
				EditOp{Path: path, Value: val, Action: "replace", Old: v.Text()}, nil
		}
	}

	// Insert new setting cleanly before the closing brace of targetBody.
	closePos := targetBody.Span().End - 1
	if closePos < targetBody.Span().Start || src[closePos] != '}' {
		return bytePatch{}, EditOp{}, fmt.Errorf("target block for %q has unexpected closing delimiter", path)
	}
	indent := detectBodyIndent(src, targetBody)
	prefix := ""
	if closePos > 0 && src[closePos-1] != '\n' {
		prefix = "\n"
	}
	// Preserve indentation of closing brace by inserting before the line's leading spaces.
	lineStart := closePos
	for lineStart > targetBody.Span().Start && (src[lineStart-1] == ' ' || src[lineStart-1] == '\t') {
		lineStart--
	}
	ins := prefix + indent + fieldName + " = " + val + "\n"
	return bytePatch{start: lineStart, end: lineStart, text: ins},
		EditOp{Path: path, Value: val, Action: "insert"}, nil
}

func findTargetBody(root *lang.Node, segs []string) (*lang.Node, error) {
	if len(segs) == 0 {
		return nil, fmt.Errorf("empty target path")
	}
	first := segs[0]
	// Top-level document blocks: asset, meta, budget, material.<name>, output.<name>, part.<name> or direct <partname>.
	switch first {
	case "asset", "meta", "budget", "collision", "skeleton", "skin":
		for _, ch := range root.Children() {
			if ch.Kind() == "block" && ch.Field("kind") != nil && ch.Field("kind").Text() == first {
				return descendBody(ch.Field("body"), segs[1:])
			}
		}
		return nil, fmt.Errorf("top-level block %q not found", first)

	case "material":
		if len(segs) < 2 {
			return nil, fmt.Errorf("material path needs a material name")
		}
		mname := segs[1]
		for _, ch := range root.Children() {
			if ch.Kind() == "material_decl" && nodeIdent(ch.Field("name")) == mname {
				// material_decl holds a value block (pbr { ... } or selena { ... }).
				body := findFirstBody(ch)
				if body == nil {
					return nil, fmt.Errorf("material %q has no body", mname)
				}
				return descendBody(body, segs[2:])
			}
		}
		return nil, fmt.Errorf("material %q not found", mname)

	case "output", "lod", "morph", "clip", "mount", "table":
		if len(segs) < 2 {
			return nil, fmt.Errorf("%s path needs a declaration name", first)
		}
		dname := segs[1]
		for _, ch := range root.Children() {
			if ch.Kind() == "block" && ch.Field("kind") != nil && ch.Field("kind").Text() == first && matchesDeclName(ch.Field("name"), dname) {
				return descendBody(ch.Field("body"), segs[2:])
			}
		}
		return nil, fmt.Errorf("%s %q not found", first, dname)

	case "part":
		if len(segs) < 2 {
			return nil, fmt.Errorf("part path needs a part name")
		}
		return findTopPart(root, segs[1:])

	default:
		// Allow direct navigation starting at a top-level part name (e.g. goalpost/crossbar/cylinder).
		return findTopPart(root, segs)
	}
}

func findTopPart(root *lang.Node, segs []string) (*lang.Node, error) {
	pname := segs[0]
	for _, ch := range root.Children() {
		if ch.Kind() == "part_decl" && matchesDeclName(ch.Field("name"), pname) {
			return descendBody(ch.Field("body"), segs[1:])
		}
	}
	return nil, fmt.Errorf("part %q not found", pname)
}

func descendBody(body *lang.Node, segs []string) (*lang.Node, error) {
	if body == nil {
		return nil, fmt.Errorf("block has no body")
	}
	if len(segs) == 0 {
		return body, nil
	}
	target := segs[0]
	// Search direct children and transparent wrappers (mirror, when, array).
	matches := findNamedChildren(body, target)
	if len(matches) == 0 {
		return nil, fmt.Errorf("child %q not found", target)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("child %q is ambiguous (%d matches); give it a unique name", target, len(matches))
	}
	return descendBody(matches[0], segs[1:])
}

func findNamedChildren(body *lang.Node, target string) []*lang.Node {
	var out []*lang.Node
	for _, ch := range body.Children() {
		switch ch.Kind() {
		case "part_decl":
			if matchesDeclName(ch.Field("name"), target) {
				out = append(out, ch.Field("body"))
			}
		case "block":
			kind := ""
			if k := ch.Field("kind"); k != nil {
				kind = k.Text()
			}
			nm := ch.Field("name")
			if matchesDeclName(nm, target) || (nm == nil && kind == target) {
				out = append(out, ch.Field("body"))
				continue
			}
			// Also descend through mirror/array transparently if not matched directly.
			if kind == "mirror" || kind == "array" {
				out = append(out, findNamedChildren(ch.Field("body"), target)...)
			}
		case "when_block":
			if b := ch.Field("body"); b != nil {
				out = append(out, findNamedChildren(b, target)...)
			}
			if alt := ch.Field("alternative"); alt != nil {
				out = append(out, findNamedChildren(alt, target)...)
			}
		case "setting":
			// Support descending into inline blocks like `fallback = pbr { ... }`.
			if ch.Field("name") != nil && ch.Field("name").Text() == target {
				if b := findFirstBody(ch.Field("value")); b != nil {
					out = append(out, b)
				}
			}
		}
	}
	return out
}

func findFirstBody(n *lang.Node) *lang.Node {
	if n == nil {
		return nil
	}
	if n.Kind() == "body" {
		return n
	}
	if b := n.Field("body"); b != nil {
		return b
	}
	for _, ch := range n.Children() {
		if b := findFirstBody(ch); b != nil {
			return b
		}
	}
	return nil
}

func nodeIdent(n *lang.Node) string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.Text())
}

func matchesDeclName(n *lang.Node, target string) bool {
	if n == nil || target == "" {
		return false
	}
	t := strings.TrimSpace(n.Text())
	if t == target {
		return true
	}
	// Handle mirror pairs "(left, right)".
	if strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") {
		inner := strings.TrimSuffix(strings.TrimPrefix(t, "("), ")")
		for _, part := range strings.Split(inner, ",") {
			if strings.TrimSpace(part) == target {
				return true
			}
		}
	}
	return false
}

func detectBodyIndent(src []byte, body *lang.Node) string {
	for _, ch := range body.Children() {
		k := ch.Kind()
		if k == "setting" || k == "block" || k == "part_decl" || k == "row" {
			pos := ch.Span().Start
			lineStart := pos
			for lineStart > 0 && src[lineStart-1] != '\n' {
				lineStart--
			}
			ind := string(src[lineStart:pos])
			if strings.Trim(ind, " \t") == "" {
				return ind
			}
		}
	}
	// Default: parent line indent + two spaces.
	pos := body.Span().Start
	lineStart := pos
	for lineStart > 0 && src[lineStart-1] != '\n' {
		lineStart--
	}
	var spaces strings.Builder
	for i := lineStart; i < pos && (src[i] == ' ' || src[i] == '\t'); i++ {
		spaces.WriteByte(src[i])
	}
	spaces.WriteString("  ")
	return spaces.String()
}

// Keep deterministic sorting helper available if needed.
var _ = sort.Strings
