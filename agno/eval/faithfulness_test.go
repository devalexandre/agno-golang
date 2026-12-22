package eval

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
)

// fixedJudge answers every call with the next reply, recording the inputs.
type fixedJudge struct {
	replies []string
	err     error
	inputs  []string
}

func (j *fixedJudge) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	if j.err != nil {
		return nil, j.err
	}
	j.inputs = append(j.inputs, msgs[len(msgs)-1].Content)
	reply := j.replies[0]
	if len(j.replies) > 1 {
		j.replies = j.replies[1:]
	}
	return &models.MessageResponse{Content: reply}, nil
}

func oneCaseGolden() *GoldenSet {
	return &GoldenSet{Name: "t", K: 2, Cases: []GoldenCase{
		{ID: "deploy", Query: "how do I deploy?", Relevant: []GoldenRelevant{{ID: "deploy.md#2"}}, ExpectedAnswer: "make deploy"},
	}}
}

var deployHits = RetrieverFunc(func(ctx context.Context, q string, limit int) ([]Hit, error) {
	return []Hit{{ID: "deploy.md#2", Content: "Run make deploy to publish to Cloud Run."}, {ID: "other.md#0", Content: "Unrelated."}}[:limit], nil
})

func echoGenerator(answer string) Generator {
	return func(ctx context.Context, q string, hits []Hit) (string, error) { return answer, nil }
}

func TestFaithfulnessEval(t *testing.T) {
	judge := &fixedJudge{replies: []string{"```json\n" + `{"claims": [
		{"text": "the deploy uses make deploy", "supported": true, "chunk": "deploy.md#2"},
		{"text": "it takes 5 minutes", "supported": false, "chunk": ""},
		{"text": "it runs on Fridays", "supported": true, "chunk": "invented.md#9"}
	]}` + "\n```"}}
	var out bytes.Buffer
	e := &FaithfulnessEval{Retriever: deployHits, Generate: echoGenerator("Use make deploy. It takes 5 minutes, on Fridays."),
		Judge: judge, Golden: oneCaseGolden(), PrintSummary: true, Writer: &out}
	res, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := res.Cases[0]
	if !near(c.Score, 1.0/3) || res.Claims != 3 || res.Supported != 1 {
		t.Errorf("score=%v claims=%d supported=%d", c.Score, res.Claims, res.Supported)
	}
	if !c.Claims[2].UnknownChunk {
		t.Error("a claim citing a chunk outside the context should be flagged")
	}
	if len(c.Retrieved) != 2 || c.Answer == "" {
		t.Errorf("case = %+v", c)
	}
	// The judge saw exactly the hits the generator got.
	if !strings.Contains(judge.inputs[0], `<chunk id="deploy.md#2">`) || !strings.Contains(judge.inputs[0], "Unrelated.") {
		t.Errorf("judge input:\n%s", judge.inputs[0])
	}
	for _, want := range []string{"score 0.333", "unsupported: it takes 5 minutes", "invented.md#9, which was not in the context"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report misses %q:\n%s", want, out.String())
		}
	}
}

func TestFaithfulnessNoClaimsIsFaithful(t *testing.T) {
	judge := &fixedJudge{replies: []string{`{"claims": []}`}}
	res, err := (&FaithfulnessEval{Retriever: deployHits, Generate: echoGenerator("The documentation does not say."), Judge: judge, Golden: oneCaseGolden()}).Run(context.Background())
	if err != nil || res.Score != 1 {
		t.Errorf("no claims: score=%v err=%v", res.Score, err)
	}
}

func TestFaithfulnessJudgeErrors(t *testing.T) {
	base := func(j Judge, gen Generator) *FaithfulnessEval {
		return &FaithfulnessEval{Retriever: deployHits, Generate: gen, Judge: j, Golden: oneCaseGolden()}
	}
	cases := map[string]struct {
		judge Judge
		gen   Generator
		want  string
	}{
		"broken JSON":     {&fixedJudge{replies: []string{`{"claims": [{"text": "x", "supported": tru`}}, echoGenerator("a"), "JSON"},
		"no JSON":         {&fixedJudge{replies: []string{"I think it is fine."}}, echoGenerator("a"), "did not answer with JSON"},
		"no claims key":   {&fixedJudge{replies: []string{`{"score": 1}`}}, echoGenerator("a"), "no claims list"},
		"claim no text":   {&fixedJudge{replies: []string{`{"claims": [{"text": "", "supported": true}]}`}}, echoGenerator("a"), "has no text"},
		"empty response":  {&fixedJudge{replies: []string{"   "}}, echoGenerator("a"), "empty response"},
		"judge error":     {&fixedJudge{err: errors.New("ollama is down")}, echoGenerator("a"), "ollama is down"},
		"empty answer":    {&fixedJudge{replies: []string{`{"claims": []}`}}, echoGenerator(" "), "empty answer"},
		"generator error": {&fixedJudge{replies: []string{`{"claims": []}`}}, func(context.Context, string, []Hit) (string, error) { return "", errors.New("model crashed") }, "model crashed"},
	}
	for name, c := range cases {
		_, err := base(c.judge, c.gen).Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, c.want)
		}
	}
	if _, err := (&FaithfulnessEval{Golden: oneCaseGolden()}).Run(context.Background()); err == nil {
		t.Error("missing retriever accepted")
	}
}

type recordingModel struct{ got []models.Message }

func (m *recordingModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	m.got = msgs
	return &models.MessageResponse{Content: "make deploy"}, nil
}

func TestModelGenerator(t *testing.T) {
	m := &recordingModel{}
	answer, err := ModelGenerator(m, "")(context.Background(), "how?", []Hit{{ID: "a#0", Content: "run make deploy"}})
	if err != nil || answer != "make deploy" {
		t.Fatalf("answer %q err %v", answer, err)
	}
	if len(m.got) != 2 || !strings.Contains(m.got[0].Content, "[a#0]\nrun make deploy") || m.got[1].Content != "how?" {
		t.Errorf("messages = %+v", m.got)
	}
}

type optionsModel struct{ got *models.CallOptions }

func (m *optionsModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	m.got = &models.CallOptions{}
	for _, o := range opts {
		o(m.got)
	}
	return &models.MessageResponse{Content: `{"claims": []}`}, nil
}

func TestWithoutSampling(t *testing.T) {
	m := &optionsModel{}
	if _, err := WithoutSampling(m).Invoke(context.Background(), nil, models.WithTemperature(0), models.WithTopP(0.9), models.WithMaxTokens(100)); err != nil {
		t.Fatal(err)
	}
	if m.got.Temperature != nil || m.got.TopP != nil {
		t.Errorf("sampling sent: %+v", m.got)
	}
	if m.got.MaxTokens == nil || *m.got.MaxTokens != 100 {
		t.Errorf("max tokens dropped: %+v", m.got)
	}
	// The faithfulness judge goes through it with no temperature.
	if _, err := JudgeFaithfulness(context.Background(), WithoutSampling(m), oneCaseGolden().Cases[0], []Hit{{ID: "a#0", Content: "make deploy"}}, "x"); err != nil {
		t.Fatal(err)
	}
	if m.got.Temperature != nil {
		t.Error("JudgeFaithfulness sent a temperature through WithoutSampling")
	}
}
