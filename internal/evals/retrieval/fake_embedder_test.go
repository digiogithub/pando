package retrieval

import (
	"context"
	"hash/fnv"
	"math"
	"regexp"
	"strings"
)

// fakeEmbedder is a deterministic embedder for CI: a hashed bag of stemmed
// words, optionally mapped through a small bilingual concept lexicon first.
//
//   - lexicon=false ("fake-hash") has no semantic knowledge at all: it is a
//     second lexical signal. It checks that fusion does not lose what the FTS
//     leg finds.
//   - lexicon=true ("fake-concept") knows the synonyms and translations of the
//     corpus domain. It stands in for a model that does capture paraphrase and
//     cross-language meaning, so the eval exercises the vector leg, the fusion
//     and the recency tie-break end to end. Its scores say nothing about the
//     quality of a real model; run the eval with PANDO_RETRIEVAL_EMBEDDER for
//     that.
type fakeEmbedder struct {
	lexicon bool
}

const fakeDim = 384

func (f fakeEmbedder) EmbedDocuments(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = f.embed(t)
	}
	return out, nil
}

func (f fakeEmbedder) EmbedQuery(_ context.Context, text string) ([]float32, error) {
	return f.embed(text), nil
}

func (f fakeEmbedder) Dimension() int { return fakeDim }

var fakeWordRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

var accentFolder = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n")

func foldAccents(s string) string { return accentFolder.Replace(s) }

func stem(w string) string {
	for _, suf := range []string{"ing", "ies", "es", "ed", "s"} {
		if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
			return strings.TrimSuffix(w, suf)
		}
	}
	return w
}

var fakeStop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the is are was be to of in on for and or it this that we our with at by as do does did
		what which who whom when why how our us you i me my from now not no so all any there their its if then than into
		el la los las un una de del en y o que se es por para con al lo su sus mi mis le les nos ya esta este esto
		como cual cuando quien donde porque pero muy mas sin sobre entre hay ser`) {
		fakeStop[w] = true
	}
}

// concepts maps (stemmed, accent-folded) words to a shared concept token.
var concepts = map[string]string{
	// forbidden / do not touch
	"forbidden": "forbid", "frozen": "forbid", "never": "forbid", "touch": "modify", "tocar": "modify", "modify": "modify", "podemo": "can",
	"fichero": "file", "archivo": "file", "file": "file",
	// retries / backoff / wait
	"retri": "retry", "retry": "retry", "reintento": "retry", "backoff": "retry", "attempt": "retry", "failed": "fail", "wait": "delay",
	"delay": "delay", "estrategia": "policy", "decision": "policy", "pago": "payment", "payment": "payment", "charge": "payment",
	// on-call
	"call": "oncall", "duty": "oncall", "guardia": "oncall", "engineer": "person", "incident": "oncall", "semana": "week", "week": "week",
	// flaky test
	"flaky": "unstable", "unstable": "unstable", "reconciliation": "reconcile", "reconcile": "reconcile", "testledgerreconcile": "reconcile",
	// deploy
	"deploy": "deploy", "rollout": "deploy", "desplegamo": "deploy", "release": "version", "version": "version", "scheduled": "when",
	"thursday": "when", "cuando": "when",
	// owner / review
	"owned": "owner", "owner": "owner", "review": "review", "reviews": "review", "ledger": "accounting", "accounting": "accounting",
	// cache / dashboard
	"cache": "cache", "cache.ttl_second": "cache", "cach": "cache", "configuracion": "config", "config": "config", "panel": "dashboard",
	"dashboard": "dashboard",
	// mixed-session Spanish facts
	"puerto": "port", "port": "port", "staging": "staging", "datos": "database", "database": "database",
	"pnpm": "pnpm", "npm": "pnpm", "dependencia": "dependency", "frontend": "frontend", "package": "pnpm", "manager": "pnpm",
	"informe": "report", "report": "report", "exporten": "export", "export": "export", "formato": "format", "format": "format", "csv": "format",
	"timeout": "timeout", "gateway": "gateway", "segundo": "second", "second": "second",
	// batch size
	"batch": "batch", "size": "size", "max": "max",
}

func (f fakeEmbedder) embed(text string) []float32 {
	v := make([]float32, fakeDim)
	for _, w := range fakeWordRe.FindAllString(strings.ToLower(foldAccents(text)), -1) {
		if fakeStop[w] {
			continue
		}
		tok := stem(w)
		weight := float32(1)
		if f.lexicon {
			if c, ok := concepts[tok]; ok {
				tok = "concept:" + c
				weight = 2
			} else if c, ok := concepts[w]; ok {
				tok = "concept:" + c
				weight = 2
			}
		}
		h := fnv.New64a()
		h.Write([]byte(tok))
		sum := h.Sum64()
		idx := int(sum % fakeDim)
		if (sum>>32)&1 == 1 {
			v[idx] -= weight
		} else {
			v[idx] += weight
		}
	}
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		v[0] = 1
		return v
	}
	n = math.Sqrt(n)
	for i := range v {
		v[i] = float32(float64(v[i]) / n)
	}
	return v
}
