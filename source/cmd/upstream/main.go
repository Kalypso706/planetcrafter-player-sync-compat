// upstream prepares and tracks pull requests for community mod repairs.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	repoPattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_.-]{1,100}$`)
	pullPattern  = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_.-]{1,100})/pull/([1-9][0-9]*)$`)
	ownerPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}$`)
)

const usage = `Usage:
  upstream propose -repo OWNER/REPO -head OWNER:BRANCH -base BRANCH -title TITLE -body-file FILE [-submit]
  upstream status -repo OWNER/REPO -pr https://github.com/OWNER/REPO/pull/NUMBER

Propose previews the request by default. Add -submit to create it on GitHub.`

type ghRunner func(args ...string) ([]byte, error)

func run(args []string, out, diagnostics io.Writer, gh ghRunner) error {
	if len(args) == 0 {
		fmt.Fprintln(diagnostics, usage)
		return flag.ErrHelp
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(out, usage)
		return nil
	}
	switch args[0] {
	case "propose":
		return propose(args[1:], out, diagnostics, gh)
	case "status":
		return status(args[1:], out, diagnostics, gh)
	default:
		return fmt.Errorf("unknown command %q. Use upstream help", args[0])
	}
}

func propose(args []string, out, diagnostics io.Writer, gh ghRunner) error {
	flags := flag.NewFlagSet("propose", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	repo := flags.String("repo", "", "upstream GitHub repository, OWNER/REPO")
	head := flags.String("head", "", "published branch, OWNER:BRANCH or BRANCH")
	base := flags.String("base", "", "target branch in the upstream repository")
	title := flags.String("title", "", "pull request title")
	bodyFile := flags.String("body-file", "", "reviewed Markdown file")
	submit := flags.Bool("submit", false, "create the pull request on GitHub")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !validRepo(*repo) || !validHead(*head) || !validBranch(*base) ||
		strings.TrimSpace(*title) == "" || len(*title) > 256 || strings.ContainsAny(*title, "\r\n") || *bodyFile == "" {
		return errors.New("specify -repo, -head, -base, -title and -body-file. Use upstream propose -h")
	}
	path, err := filepath.Abs(*bodyFile)
	if err != nil {
		return fmt.Errorf("resolve body file: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("open body file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 64*1024 {
		return errors.New("body file must be a regular file containing 1 to 65536 bytes")
	}
	if !*submit {
		fmt.Fprintf(out, "Preview pull request to github.com/%s\nHead %s\nBase %s\nTitle %s\nBody %s\nUse -submit to create the pull request.\n",
			*repo, *head, *base, *title, path)
		return nil
	}
	response, err := gh("pr", "create", "--repo=github.com/"+*repo, "--head="+*head,
		"--base="+*base, "--title="+*title, "--body-file="+path)
	if err != nil {
		return fmt.Errorf("GitHub did not return a pull request URL. Check the upstream repository before retrying: %w", err)
	}
	link := strings.TrimSpace(string(response))
	if !matchesPull(link, *repo) {
		return errors.New("GitHub returned an unexpected URL. Check the upstream repository before retrying")
	}
	fmt.Fprintln(out, link)
	return nil
}

type pullStatus struct {
	URL      string     `json:"url"`
	State    string     `json:"state"`
	MergedAt *time.Time `json:"mergedAt"`
}

func status(args []string, out, diagnostics io.Writer, gh ghRunner) error {
	flags := flag.NewFlagSet("status", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	repo := flags.String("repo", "", "upstream GitHub repository, OWNER/REPO")
	link := flags.String("pr", "", "pull request URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || !matchesPull(*link, *repo) {
		return errors.New("set -repo and give a github.com pull request URL for that repository with -pr")
	}
	response, err := gh("pr", "view", *link, "--repo=github.com/"+*repo, "--json=url,state,mergedAt")
	if err != nil {
		return err
	}
	var result pullStatus
	if err := json.Unmarshal(response, &result); err != nil {
		return fmt.Errorf("decode GitHub status: %w", err)
	}
	if !strings.EqualFold(result.URL, *link) || !validStatus(result) {
		return errors.New("GitHub returned an unexpected pull request or state")
	}
	return json.NewEncoder(out).Encode(result)
}

func validRepo(repo string) bool {
	if !repoPattern.MatchString(repo) {
		return false
	}
	_, name, _ := strings.Cut(repo, "/")
	return name != "." && name != ".."
}

func matchesPull(link, repo string) bool {
	match := pullPattern.FindStringSubmatch(link)
	return validRepo(repo) && len(match) == 3 && strings.EqualFold(repo, match[1])
}

func validBranch(name string) bool {
	// Git rejects several ref spellings that could resolve to another revision.
	if name == "" || name == "@" || strings.HasPrefix(name, "-") ||
		strings.HasSuffix(name, ".") || strings.Contains(name, "..") ||
		strings.Contains(name, "@{") || strings.ContainsAny(name, " ~^:?*[\\") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

func validHead(head string) bool {
	owner, branch, qualified := strings.Cut(head, ":")
	if qualified {
		return ownerPattern.MatchString(owner) && validBranch(branch)
	}
	return validBranch(head)
}

func validStatus(result pullStatus) bool {
	switch result.State {
	case "OPEN", "CLOSED":
		return result.MergedAt == nil
	case "MERGED":
		return result.MergedAt != nil && !result.MergedAt.IsZero()
	default:
		return false
	}
}

func invokeGH(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "gh", args...)
	command.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_HOST=github.com", "GH_DEBUG=",
		"GH_NO_UPDATE_NOTIFIER=1", "GH_NO_EXTENSION_UPDATE_NOTIFIER=1")
	var diagnostics bytes.Buffer
	command.Stderr = &diagnostics
	response, err := command.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("GitHub CLI timed out: %w", ctx.Err())
	}
	if err != nil {
		message := strings.TrimSpace(diagnostics.String())
		if message != "" {
			return nil, fmt.Errorf("GitHub CLI: %s (%w)", message, err)
		}
		return nil, fmt.Errorf("GitHub CLI: %w", err)
	}
	return response, nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr, invokeGH); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
