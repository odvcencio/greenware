package recall

import (
	"hash/fnv"
	"math"
	"strings"
	"unicode"
)

// DefaultEmbedDim is the dimension of the built-in deterministic feature-hashing
// embedder used when no external neural embedding provider (such as EOS) is
// supplied. It is strictly deterministic, pure Go, and runs with zero network
// or GPU dependencies.
const DefaultEmbedDim = 128

// LexicalHashProvider is a deterministic, zero-dependency embedding provider
// combining identifier-split unigrams, bigrams, and character trigrams into a
// unit-length float32 vector via signed feature hashing. It implements
// corkscrewdb.Provider and corkscrewdb.BatchProvider.
type LexicalHashProvider struct {
	dim int
}

// NewLexicalHashProvider returns a deterministic offline embedder of dimension dim.
func NewLexicalHashProvider(dim int) *LexicalHashProvider {
	if dim <= 0 {
		dim = DefaultEmbedDim
	}
	return &LexicalHashProvider{dim: dim}
}

func (p *LexicalHashProvider) Dim() int           { return p.dim }
func (p *LexicalHashProvider) Close() error       { return nil }
func (p *LexicalHashProvider) ProviderID() string { return "greenware-lexical-hash-v1" }
func (p *LexicalHashProvider) Deterministic() bool {
	return true
}

func (p *LexicalHashProvider) Encode(text string) ([]float32, error) {
	return p.embed(text), nil
}

func (p *LexicalHashProvider) EncodeBatch(texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = p.embed(t)
	}
	return out, nil
}

func (p *LexicalHashProvider) embed(text string) []float32 {
	vec := make([]float64, p.dim)
	tokens := splitCodeTokens(text)
	if len(tokens) == 0 {
		out := make([]float32, p.dim)
		out[0] = 1
		return out
	}

	addFeature := func(feat string, weight float64) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feat))
		sum := h.Sum64()
		idx := int(sum % uint64(p.dim))
		sign := 1.0
		if (sum>>63)&1 == 1 {
			sign = -1.0
		}
		vec[idx] += sign * weight
	}

	for i, tok := range tokens {
		addFeature("u:"+tok, 2.0)
		if i+1 < len(tokens) {
			addFeature("b:"+tok+"_"+tokens[i+1], 1.25)
		}
		if len(tok) >= 3 {
			padded := "^" + tok + "$"
			for k := 0; k+3 <= len(padded); k++ {
				addFeature("g:"+padded[k:k+3], 0.45)
			}
		}
	}

	var normSq float64
	for _, v := range vec {
		normSq += v * v
	}
	out := make([]float32, p.dim)
	if normSq <= 1e-18 {
		out[0] = 1
		return out
	}
	inv := 1.0 / math.Sqrt(normSq)
	for i, v := range vec {
		out[i] = float32(v * inv)
	}
	return out
}

// splitCodeTokens splits camelCase, snake_case, kebab-case, and paths into
// lowercase semantic tokens suitable for `.gw` and 3D engineering text.
func splitCodeTokens(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(runes[i-1]) {
			flush()
		}
		cur.WriteRune(r)
	}
	flush()
	return out
}
