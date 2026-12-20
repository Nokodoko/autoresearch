package marketing

import (
	"context"
	"errors"
	"testing"

	"github.com/n0ko/autoresearch/internal/llm"
)

// stubProvider is a minimal llm.Provider returning a fixed proposal, so the
// adapter can be tested without a network or LLM.
type stubProvider struct {
	proposal *llm.Proposal
	err      error
	gotReq   llm.ProposalRequest
}

func (s *stubProvider) Propose(_ context.Context, req llm.ProposalRequest) (*llm.Proposal, error) {
	s.gotReq = req
	return s.proposal, s.err
}

func (s *stubProvider) Name() string { return "stub" }

func TestLLMGeneratorMapsProposalToDraft(t *testing.T) {
	sp := &stubProvider{proposal: &llm.Proposal{
		NewContent:  "Try our new loop today.",
		Description: "Launch announcement",
	}}
	gen := NewLLMGenerator(sp)

	got, err := gen.Generate(context.Background(), DraftRequest{Channel: "blog"})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if got.Body != "Try our new loop today." {
		t.Errorf("body = %q", got.Body)
	}
	if got.Title != "Launch announcement" {
		t.Errorf("title = %q, want description", got.Title)
	}
	if got.Channel != "blog" {
		t.Errorf("channel = %q, want blog", got.Channel)
	}
	// The adapter must pass the draft-only constraint to the model.
	if !contains(sp.gotReq.Constraints, "this is a draft for human review; never publish or send") {
		t.Errorf("constraints missing draft-only guard: %v", sp.gotReq.Constraints)
	}
}

func TestLLMGeneratorEmptyBodyIsError(t *testing.T) {
	sp := &stubProvider{proposal: &llm.Proposal{NewContent: "", Description: "x"}}
	gen := NewLLMGenerator(sp)
	if _, err := gen.Generate(context.Background(), DraftRequest{Channel: "blog"}); err == nil {
		t.Error("empty body must be an error")
	}
}

func TestLLMGeneratorProviderErrorPropagates(t *testing.T) {
	sp := &stubProvider{err: errors.New("llm down")}
	gen := NewLLMGenerator(sp)
	if _, err := gen.Generate(context.Background(), DraftRequest{Channel: "blog"}); err == nil {
		t.Error("provider error must propagate")
	}
}

func TestLLMGeneratorTitleFallsBackToFirstLine(t *testing.T) {
	sp := &stubProvider{proposal: &llm.Proposal{
		NewContent:  "Headline here\nsecond line",
		Description: "",
	}}
	gen := NewLLMGenerator(sp)
	got, err := gen.Generate(context.Background(), DraftRequest{Channel: "blog"})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if got.Title != "Headline here" {
		t.Errorf("title = %q, want first line", got.Title)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
