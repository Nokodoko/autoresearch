package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ClaudeCLIProvider implements the Provider interface using the claude CLI subprocess.
// This provider does not require ANTHROPIC_API_KEY — it relies on the user's OAuth
// session (e.g. Claude Max subscription) via the locally installed claude binary.
type ClaudeCLIProvider struct {
	binaryPath string
	model      string
}

// NewClaudeCLIProvider creates a Provider that invokes the claude CLI binary.
func NewClaudeCLIProvider(model string) (*ClaudeCLIProvider, error) {
	binaryPath, err := exec.LookPath("claude")
	if err != nil {
		return nil, fmt.Errorf("claude CLI not found in PATH: %w", err)
	}

	return &ClaudeCLIProvider{
		binaryPath: binaryPath,
		model:      model,
	}, nil
}

func (c *ClaudeCLIProvider) Name() string {
	return "claude-cli"
}

// Propose invokes `claude -p <user_prompt> --system-prompt <system_prompt> --output-format json [--model <model>]`
// and parses the proposal JSON from the result field.
func (c *ClaudeCLIProvider) Propose(ctx context.Context, req ProposalRequest) (*Proposal, error) {
	systemPrompt := BuildSystemPrompt(req.MetricName, req.MetricDirection)
	userPrompt := BuildUserPrompt(req.FileContents, req.PastResults, req.BestMetric, req.MetricName, req.OB1History)

	args := []string{
		"-p", userPrompt,
		"--system-prompt", systemPrompt,
		"--output-format", "json",
	}
	if c.model != "" {
		args = append(args, "--model", c.model)
	}

	// Run claude from the user's home directory so it resolves OAuth tokens from
	// ~/.claude/ regardless of the worktree CWD autoresearch is operating in.
	// The prompt already contains all file content, so CWD is irrelevant here.
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = os.Getenv("HOME")
	}

	cmd := exec.CommandContext(ctx, c.binaryPath, args...)
	cmd.Dir = homeDir
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("claude CLI error: %w\nOutput: %s", err, string(out[:min(len(out), 500)]))
	}

	text, err := extractCLIResult(out)
	if err != nil {
		return nil, fmt.Errorf("claude CLI response: %w", err)
	}

	jsonStr := extractJSON(text)

	var proposal Proposal
	if err := json.Unmarshal([]byte(jsonStr), &proposal); err != nil {
		return nil, fmt.Errorf("parsing proposal JSON from claude CLI: %w\nRaw: %s", err, text[:min(len(text), 500)])
	}

	if proposal.TargetFile == "" || proposal.NewContent == "" {
		return nil, fmt.Errorf("incomplete proposal from claude CLI: missing target_file or new_content")
	}

	return &proposal, nil
}

// claudeCLIOutput is the JSON envelope returned by `claude -p --output-format json`.
type claudeCLIOutput struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

// extractCLIResult parses the claude CLI JSON envelope and returns the text result.
func extractCLIResult(raw []byte) (string, error) {
	var envelope claudeCLIOutput
	if err := json.Unmarshal(raw, &envelope); err != nil {
		// Fall back: treat entire output as plain text.
		return strings.TrimSpace(string(raw)), nil
	}

	if envelope.IsError {
		return "", fmt.Errorf("claude CLI returned error: %s", envelope.Result)
	}

	if envelope.Result == "" {
		return "", fmt.Errorf("empty result from claude CLI")
	}

	return strings.TrimSpace(envelope.Result), nil
}
