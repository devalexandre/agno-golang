package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleGolden = `name: docs-project
k: 4
cases:
  - id: deploy-cloud-run
    query: "como faço deploy do serviço?"
    relevant:
      - id: "deploy/cloud-run.md#2"
        grade: 2
      - id: "deploy/cloud-run.md#3"
        grade: 1
    expected_answer: "Pelo comando make deploy, que publica no Cloud Run."
    tags: [smoke]
  - id: limite-desconto
    query: "qual o limite de desconto por pedido?"
    relevant:
      - id: "regras/pedido.asp.md#5"
    tags: [smoke, regras]
  - id: sem-tag
    query: "outra pergunta"
    relevant:
      - id: "outro.md#0"
`

func TestParseGoldenSet(t *testing.T) {
	g, err := ParseGoldenSet([]byte(sampleGolden))
	if err != nil {
		t.Fatal(err)
	}
	if g.Name != "docs-project" || g.K != 4 || len(g.Cases) != 3 {
		t.Fatalf("parsed %+v", g)
	}
	grades := g.Cases[0].Grades()
	if grades["deploy/cloud-run.md#2"] != 2 || grades["deploy/cloud-run.md#3"] != 1 {
		t.Errorf("grades = %v", grades)
	}
	if g.Cases[1].Grades()["regras/pedido.asp.md#5"] != 1 {
		t.Error("a missing grade should default to 1")
	}
	if n := len(g.Filter("smoke")); n != 2 {
		t.Errorf("Filter(smoke) = %d cases, want 2", n)
	}
	if n := len(g.Filter("regras", "nope")); n != 1 {
		t.Errorf("Filter(regras, nope) = %d cases, want 1", n)
	}
	if n := len(g.Filter()); n != 3 {
		t.Errorf("Filter() = %d cases, want 3", n)
	}
	if ids := g.RelevantIDs(); len(ids) != 4 || ids[0] != "deploy/cloud-run.md#2" {
		t.Errorf("RelevantIDs = %v", ids)
	}
	if g.k(0) != 4 || g.k(7) != 7 || (&GoldenSet{}).k(0) != DefaultK {
		t.Error("k fallback is wrong")
	}
}

func TestGoldenSetValidation(t *testing.T) {
	bad := `name: x
k: -1
cases:
  - id: a
    query: q
    relevant: []
  - id: a
    query: ""
    relevant:
      - id: c
        grade: 4
      - id: c
  - query: q
    relevant:
      - id: d
        grade: 0
`
	_, err := ParseGoldenSet([]byte(bad))
	if err == nil {
		t.Fatal("invalid golden set accepted")
	}
	for _, want := range []string{
		"k must not be negative",
		`case "a": relevant needs at least one chunk`,
		`case "a": id is used by another case`,
		`case "a": query is required`,
		`grade 4, want 0 to 3`,
		`"c" is listed twice`,
		"case 3: id is required",
		"every relevant chunk has grade 0",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q:\n%v", want, err)
		}
	}
	if _, err := ParseGoldenSet([]byte("name: x\ncases:\n  - id: a\n    query: q\n    relevent:\n      - id: b\n")); err == nil || !strings.Contains(err.Error(), "relevent") {
		t.Errorf("a misspelled field should be an error, got %v", err)
	}
	if _, err := ParseGoldenSet([]byte("name: x\n")); err == nil {
		t.Error("a set without cases was accepted")
	}
}

func TestLoadGoldenSet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "golden.yaml")
	os.WriteFile(path, []byte(sampleGolden), 0o644)
	g, err := LoadGoldenSet(path)
	if err != nil {
		t.Fatal(err)
	}
	if g.Path != path {
		t.Errorf("Path = %q", g.Path)
	}
	if _, err := LoadGoldenSet(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("missing file accepted")
	}
}
