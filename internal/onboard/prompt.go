package onboard

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	// GitHubFineGrainedPATURL is the GitHub settings URL for creating a fine-grained PAT.
	GitHubFineGrainedPATURL = "https://github.com/settings/personal-access-tokens/new"
)

// PrintTokenInstructions prints the exact GitHub fine-grained PAT URL and required permissions.
func PrintTokenInstructions(w io.Writer, repo string) {
	if w == nil {
		return
	}
	_, _ = fmt.Fprintln(w, "GitHub fine-grained personal access token required.")
	_, _ = fmt.Fprintf(w, "Create one at: %s\n", GitHubFineGrainedPATURL)
	if strings.TrimSpace(repo) != "" {
		_, _ = fmt.Fprintf(w, "Repository access: Only select repositories -> %s\n", strings.TrimSpace(repo))
	}
	_, _ = fmt.Fprintln(w, "Required repository permissions:")
	_, _ = fmt.Fprintln(w, "  - Contents: Read and write")
	_, _ = fmt.Fprintln(w, "  - Issues: Read and write")
	_, _ = fmt.Fprintln(w, "  - Pull requests: Read and write")
	_, _ = fmt.Fprintln(w, "  - Metadata: Read-only")
}

// PromptHiddenToken prints PAT instructions to promptOut and reads a token from os.Stdin
// with terminal echo disabled so the secret is never echoed to the screen.
func PromptHiddenToken(promptOut io.Writer, repo string) (string, error) {
	PrintTokenInstructions(promptOut, repo)
	if promptOut != nil {
		_, _ = fmt.Fprint(promptOut, "Paste GitHub token (input hidden): ")
	}
	tok, err := readHiddenLine(os.Stdin)
	if promptOut != nil {
		_, _ = fmt.Fprintln(promptOut)
	}
	if err != nil {
		return "", err
	}
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return "", errors.New("empty GitHub token")
	}
	return tok, nil
}

func readLineFromReader(r io.Reader) (string, error) {
	reader := bufio.NewReader(r)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}
