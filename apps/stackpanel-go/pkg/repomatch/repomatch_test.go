package repomatch

import (
	"reflect"
	"testing"
)

func TestEvaluateMatchesWithAliasesAndDimensions(t *testing.T) {
	profile := Profile{
		Languages:  []string{"TypeScript", "Python"},
		Frameworks: []string{"Next.js"},
		Tools:      []string{"oxlint", "playwright"},
		Services:   []string{"PostgreSQL"},
		Deployment: []string{"fly.io"},
	}

	// Empty matcher never matches.
	if ok, reasons := Evaluate(Matcher{}, profile); ok || len(reasons) != 0 {
		t.Fatalf("empty matcher should not match: ok=%v reasons=%v", ok, reasons)
	}

	// OR within a single dimension + canonical aliases.
	ok, reasons := Evaluate(Matcher{Languages: []string{"ts", "rust"}}, profile)
	if !ok || !reflect.DeepEqual(reasons, []string{"language:ts"}) {
		t.Fatalf("expected language:ts match, got ok=%v reasons=%v", ok, reasons)
	}

	// Multiple hits within a dimension are sorted deterministically.
	ok, reasons = Evaluate(Matcher{Languages: []string{"py", "typescript"}}, profile)
	if !ok || !reflect.DeepEqual(reasons, []string{"language:py", "language:ts"}) {
		t.Fatalf("expected py+ts match, got ok=%v reasons=%v", ok, reasons)
	}

	// AND across dimensions.
	ok, reasons = Evaluate(Matcher{
		Languages:  []string{"ts"},
		Frameworks: []string{"nextjs"},
		Tools:      []string{"oxlint"},
		Services:   []string{"postgres"},
		Deployment: []string{"fly"},
	}, profile)
	want := []string{"deployment:fly", "framework:nextjs", "language:ts", "service:postgres", "tool:oxlint"}
	if !ok || !reflect.DeepEqual(reasons, want) {
		t.Fatalf("expected full multi-dimension match %v, got ok=%v reasons=%v", want, ok, reasons)
	}

	// Missing one required dimension fails the match.
	if ok, _ := Evaluate(Matcher{Languages: []string{"ts"}, Frameworks: []string{"astro"}}, profile); ok {
		t.Fatal("matcher with unmet framework dimension should not match")
	}
}

func TestNormalizeProfile(t *testing.T) {
	got := NormalizeProfile(Profile{
		Languages: []string{"TypeScript", "ts", " Python ", ""},
		Services:  []string{"PostgreSQL", "pg"},
	})
	want := Profile{
		Languages: []string{"py", "ts"},
		Services:  []string{"postgres"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeProfile = %+v, want %+v", got, want)
	}
}
