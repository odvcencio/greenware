package tools

import (
	"fmt"
	"strings"

	"m31labs.dev/greenware/lang"
)

// EditSpec is one exported path=value edit for ApplyEditSpecs.
type EditSpec struct {
	Path  string `json:"path"`
	Value string `json:"value"`
}

// ApplyEditSpecs applies a sequence of structural path=value edits to src
// while preserving comments and formatting outside touched spans.
func ApplyEditSpecs(src []byte, edits []EditSpec) ([]byte, []EditOp, error) {
	raw := make([]struct{ path, val string }, len(edits))
	for i, e := range edits {
		raw[i] = struct{ path, val string }{path: e.Path, val: e.Value}
	}
	return ApplyEdits(src, raw)
}

// EnsureImport idempotently adds `import "<path>" as <alias>` after the edition
// header (or after existing imports) if an equivalent import is not already present.
func EnsureImport(src []byte, importPath, alias string) ([]byte, bool, error) {
	out, _, added, err := EnsureImportWithAlias(src, importPath, alias)
	return out, added, err
}

// EnsureImportWithAlias ensures importPath is imported in src and returns the
// ACTUAL effective qualifier alias (e.g., if the file already has
// `import "std/hardware" as fasteners`, returns alias="fasteners", added=false).
func EnsureImportWithAlias(src []byte, importPath, preferredAlias string) ([]byte, string, bool, error) {
	importPath = strings.TrimSpace(importPath)
	preferredAlias = strings.TrimSpace(preferredAlias)
	if importPath == "" || preferredAlias == "" {
		return nil, "", false, fmt.Errorf("import path and alias are required")
	}
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, "", false, fmt.Errorf("source has syntax errors before EnsureImport")
	}
	root := tree.Root()
	insertAt := 0
	foundEdition := false
	for _, ch := range root.Children() {
		switch ch.Kind() {
		case "edition_decl":
			insertAt = ch.Span().End
			foundEdition = true
		case "import_decl":
			pNode := ch.Field("path")
			if pNode != nil {
				rawPath := strings.Trim(pNode.Text(), `"`)
				if rawPath == importPath {
					resolvedAlias := ""
					if aNode := ch.Field("alias"); aNode != nil {
						resolvedAlias = strings.TrimSpace(aNode.Text())
					} else {
						q := rawPath
						if i := strings.LastIndex(q, "/"); i >= 0 {
							q = q[i+1:]
						}
						q, _, _ = strings.Cut(q, "@")
						resolvedAlias = strings.TrimSuffix(q, ".gw")
					}
					return append([]byte(nil), src...), resolvedAlias, false, nil
				}
			}
			insertAt = ch.Span().End
		}
	}
	if !foundEdition {
		return nil, "", false, fmt.Errorf("missing edition header in source")
	}
	for insertAt < len(src) && (src[insertAt] == ' ' || src[insertAt] == '\t') {
		insertAt++
	}
	prefix := "\n"
	if insertAt < len(src) && src[insertAt] == '\n' {
		insertAt++
		prefix = ""
	}
	line := fmt.Sprintf("%simport %q as %s\n", prefix, importPath, preferredAlias)
	out := make([]byte, 0, len(src)+len(line))
	out = append(out, src[:insertAt]...)
	out = append(out, line...)
	out = append(out, src[insertAt:]...)
	return out, preferredAlias, true, nil
}

// InsertTopLevel inserts a top-level declaration (e.g. a `material` or `param`
// or `part`) cleanly before the first `part` or `output` block, preserving all
// comments and surrounding formatting.
func InsertTopLevel(src []byte, snippet string) ([]byte, error) {
	snippet = strings.TrimSpace(snippet)
	if snippet == "" {
		return nil, fmt.Errorf("empty top-level snippet")
	}
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, fmt.Errorf("source has syntax errors before InsertTopLevel")
	}
	root := tree.Root()
	insertAt := len(src)
	for _, ch := range root.Children() {
		k := ch.Kind()
		if k == "part_decl" || (k == "block" && ch.Field("kind") != nil && ch.Field("kind").Text() == "output") {
			insertAt = ch.Span().Start
			break
		}
	}
	ins := snippet + "\n\n"
	if insertAt > 0 && src[insertAt-1] != '\n' {
		ins = "\n\n" + ins
	}
	out := make([]byte, 0, len(src)+len(ins))
	out = append(out, src[:insertAt]...)
	out = append(out, ins...)
	out = append(out, src[insertAt:]...)
	return out, nil
}

// InsertBlock inserts a `.gw` item snippet (shape, nested part, socket, or
// template call) inside the target container path (e.g. "bracket" or
// "part.bracket" or "bracket/subpart") while preserving comments and indentation.
func InsertBlock(src []byte, parentPath, snippet string) ([]byte, error) {
	snippet = strings.TrimSpace(snippet)
	if snippet == "" {
		return nil, fmt.Errorf("empty block snippet")
	}
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, fmt.Errorf("source has syntax errors before InsertBlock")
	}
	var segs []string
	if strings.Contains(parentPath, "/") {
		segs = strings.Split(parentPath, "/")
	} else if strings.Contains(parentPath, ".") {
		segs = strings.Split(parentPath, ".")
	} else if strings.TrimSpace(parentPath) != "" {
		segs = []string{strings.TrimSpace(parentPath)}
	}
	body, err := findTargetBody(tree.Root(), segs)
	if err != nil {
		return nil, fmt.Errorf("insert into %q: %w", parentPath, err)
	}
	closePos := body.Span().End - 1
	if closePos < body.Span().Start || src[closePos] != '}' {
		return nil, fmt.Errorf("target block %q has unexpected closing brace", parentPath)
	}
	indent := detectBodyIndent(src, body)
	lineStart := closePos
	for lineStart > body.Span().Start && (src[lineStart-1] == ' ' || src[lineStart-1] == '\t') {
		lineStart--
	}

	// Indent every line of snippet cleanly to match body indentation.
	rawLines := strings.Split(snippet, "\n")
	var indented strings.Builder
	if lineStart > 0 && src[lineStart-1] != '\n' {
		indented.WriteByte('\n')
	}
	for _, ln := range rawLines {
		if strings.TrimSpace(ln) == "" {
			indented.WriteByte('\n')
			continue
		}
		indented.WriteString(indent)
		indented.WriteString(ln)
		indented.WriteByte('\n')
	}
	ins := indented.String()
	out := make([]byte, 0, len(src)+len(ins))
	out = append(out, src[:lineStart]...)
	out = append(out, ins...)
	out = append(out, src[lineStart:]...)
	return out, nil
}

// DeleteBlock removes the named block/part/shape/socket/material at targetPath
// (e.g. "bracket/collar" or "material.paint") using exact tree-sitter byte spans,
// preserving all surrounding comments and formatting.
func DeleteBlock(src []byte, targetPath string) ([]byte, error) {
	tree := lang.Parse(src)
	if tree.HasErrors() {
		return nil, fmt.Errorf("source has syntax errors before DeleteBlock")
	}
	node, err := findTargetNode(tree.Root(), targetPath)
	if err != nil {
		return nil, fmt.Errorf("delete %q: %w", targetPath, err)
	}
	start := node.Span().Start
	end := node.Span().End
	// Trim leading horizontal spaces on the deleted node's opening line.
	for start > 0 && (src[start-1] == ' ' || src[start-1] == '\t') {
		start--
	}
	// Trim trailing single newline so deletion leaves no awkward double blank line.
	if end < len(src) && src[end] == '\r' {
		end++
	}
	if end < len(src) && src[end] == '\n' {
		end++
	}
	out := make([]byte, 0, len(src)-(end-start))
	out = append(out, src[:start]...)
	out = append(out, src[end:]...)
	return out, nil
}

func findTargetNode(root *lang.Node, targetPath string) (*lang.Node, error) {
	if strings.HasPrefix(targetPath, "material.") {
		mname := strings.TrimPrefix(targetPath, "material.")
		for _, ch := range root.Children() {
			if ch.Kind() == "material_decl" && nodeIdent(ch.Field("name")) == mname {
				return ch, nil
			}
		}
		return nil, fmt.Errorf("material %q not found", mname)
	}
	if strings.HasPrefix(targetPath, "param.") {
		pname := strings.TrimPrefix(targetPath, "param.")
		for _, ch := range root.Children() {
			if ch.Kind() == "param_decl" && nodeIdent(ch.Field("name")) == pname {
				return ch, nil
			}
		}
		return nil, fmt.Errorf("param %q not found", pname)
	}

	var segs []string
	if strings.Contains(targetPath, "/") {
		segs = strings.Split(targetPath, "/")
	} else {
		segs = strings.Split(targetPath, ".")
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("empty target path")
	}
	if segs[0] == "part" {
		segs = segs[1:]
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("missing part name")
	}
	// Find top-level part.
	var topPart *lang.Node
	for _, ch := range root.Children() {
		if ch.Kind() == "part_decl" && matchesDeclName(ch.Field("name"), segs[0]) {
			topPart = ch
			break
		}
	}
	if topPart == nil {
		return nil, fmt.Errorf("part %q not found", segs[0])
	}
	if len(segs) == 1 {
		return topPart, nil
	}
	body := topPart.Field("body")
	for i := 1; i < len(segs)-1; i++ {
		matches := findNamedChildren(body, segs[i])
		if len(matches) != 1 {
			return nil, fmt.Errorf("segment %q matched %d children", segs[i], len(matches))
		}
		body = matches[0]
	}
	last := segs[len(segs)-1]
	matches := findNamedChildNodes(body, last)
	if len(matches) == 0 {
		return nil, fmt.Errorf("child %q not found", last)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("child %q is ambiguous (%d matches)", last, len(matches))
	}
	return matches[0], nil
}

func findNamedChildNodes(body *lang.Node, target string) []*lang.Node {
	var out []*lang.Node
	for _, ch := range body.Children() {
		switch ch.Kind() {
		case "part_decl":
			if matchesDeclName(ch.Field("name"), target) {
				out = append(out, ch)
			}
		case "block":
			kind := ""
			if k := ch.Field("kind"); k != nil {
				kind = k.Text()
			}
			nm := ch.Field("name")
			if matchesDeclName(nm, target) || (nm == nil && kind == target) {
				out = append(out, ch)
				continue
			}
			if kind == "mirror" || kind == "array" {
				out = append(out, findNamedChildNodes(ch.Field("body"), target)...)
			}
		case "when_block":
			if b := ch.Field("body"); b != nil {
				out = append(out, findNamedChildNodes(b, target)...)
			}
			if alt := ch.Field("alternative"); alt != nil {
				out = append(out, findNamedChildNodes(alt, target)...)
			}
		}
	}
	return out
}
