package marketing

import (
	"context"
	"fmt"

	"github.com/n0ko/autoresearch/internal/llm"
)

// llmGenerator adapts an llm.Provider (which proposes code changes) into a
// DraftGenerator (which proposes marketing copy). The provider's NewContent
// becomes the draft body and its Description becomes the title; the target-file
// notion is unused for marketing.
type llmGenerator struct {
	provider llm.Provider
}

// NewLLMGenerator returns a DraftGenerator backed by an LLM provider.
func NewLLMGenerator(provider llm.Provider) DraftGenerator {
	return &llmGenerator{provider: provider}
}

// draftPrompt is the system prompt steering the model to produce marketing copy
// rather than code. It is deliberately explicit that the output is a draft for
// human review and must not be treated as published.
const draftPrompt = `You are a marketing copywriter producing a DRAFT for human review.
Write one short piece of marketing content for the requested channel.
Return the copy as plain text (the body). Do not include code, markdown fences,
or any instruction to publish or send — this is a draft that a human will approve
or reject before it is ever seen by anyone.`

func (g *llmGenerator) Generate(ctx context.Context, req DraftRequest) (*DraftContent, error) {
	proposal, err := g.provider.Propose(ctx, llm.ProposalRequest{
		SystemPrompt: draftPrompt,
		MetricName:   "marketing_draft",
		Constraints: []string{
			fmt.Sprintf("channel: %s", req.Channel),
			"output is marketing copy, not code",
			"this is a draft for human review; never publish or send",
		},
		OB1History: req.PriorHistory,
	})
	if err != nil {
		return nil, err
	}

	body := proposal.NewContent
	if body == "" {
		return nil, fmt.Errorf("marketing: LLM returned empty draft body")
	}

	title := proposal.Description
	if title == "" {
		title = firstLine(body)
	}

	return &DraftContent{
		Channel: req.Channel,
		Title:   title,
		Body:    body,
	}, nil
}

// firstLine returns the first non-empty line of s, for use as a fallback title.
func firstLine(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			line := trimTrailingWS(s[:i])
			if line != "" {
				return line
			}
		}
	}
	return trimTrailingWS(s)
}

func trimTrailingWS(s string) string {
	end := len(s)
	for end > 0 && (s[end-1] == ' ' || s[end-1] == '\r' || s[end-1] == '\t') {
		end--
	}
	if end > 80 {
		end = 80
	}
	return s[:end]
}
