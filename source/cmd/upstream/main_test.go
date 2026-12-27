package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProposeRequiresExplicitSubmission(t *testing.T) {
	body := filepath.Join(t.TempDir(), "Reviewed fix.md")
	if err := os.WriteFile(body, []byte("Fix the startup error.\n\nTested on game version 2.210.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"propose", "-repo", "owner/mod", "-head", "contributor:repair/startup", "-base", "main",
		"-title", "Repair startup", "-body-file", body}
	var out bytes.Buffer
	noGH := func(args ...string) ([]byte, error) {
		t.Fatalf("preview ran gh %v", args)
		return nil, nil
	}
	if err := run(args, &out, io.Discard, noGH); err != nil || !strings.Contains(out.String(), "Preview pull request") {
		t.Fatalf("preview %q err=%v", out.String(), err)
	}
	out.Reset()
	gh := func(args ...string) ([]byte, error) {
		want := []string{"pr", "create", "--repo=github.com/owner/mod", "--head=contributor:repair/startup",
			"--base=main", "--title=Repair startup", "--body-file=" + body}
		if !reflect.DeepEqual(args, want) {
			t.Fatalf("got arguments %q, wanted %q", args, want)
		}
		return []byte("https://github.com/owner/mod/pull/42\n"), nil
	}
	if err := run(append(args, "-submit"), &out, io.Discard, gh); err != nil || out.String() != "https://github.com/owner/mod/pull/42\n" {
		t.Fatalf("submit %q err=%v", out.String(), err)
	}
}

func TestStatusVerifiesRepositoryAndMerge(t *testing.T) {
	const link = "https://github.com/owner/mod/pull/42"
	args := []string{"status", "-repo", "owner/mod", "-pr", link}
	for _, tc := range []struct {
		name, response string
		valid          bool
	}{
		{"open", `{"url":"` + link + `","state":"OPEN","mergedAt":null}`, true},
		{"closed", `{"url":"` + link + `","state":"CLOSED","mergedAt":null}`, true},
		{"merged", `{"url":"` + link + `","state":"MERGED","mergedAt":"2026-12-21T18:00:00Z"}`, true},
		{"missing merge time", `{"url":"` + link + `","state":"MERGED","mergedAt":null}`, false},
		{"wrong pull", `{"url":"https://github.com/owner/mod/pull/43","state":"OPEN","mergedAt":null}`, false},
		{"invalid JSON", "bad response", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(args, &out, io.Discard, func(actual ...string) ([]byte, error) {
				want := []string{"pr", "view", link, "--repo=github.com/owner/mod", "--json=url,state,mergedAt"}
				if !reflect.DeepEqual(actual, want) {
					t.Fatalf("gh arguments %v", actual)
				}
				return []byte(tc.response), nil
			})
			if (err == nil) != tc.valid {
				t.Fatalf("unexpected result %q err=%v", out.String(), err)
			}
			if tc.valid && strings.TrimSpace(out.String()) != tc.response {
				t.Fatalf("status %q", out.String())
			}
		})
	}
	for _, bad := range []string{
		"http://github.com/owner/mod/pull/42",
		"https://github.com.fake.test/owner/mod/pull/42",
		"https://github.com/other/mod/pull/42",
		"https://github.com/owner/mod/pull/42?tab=files",
	} {
		if err := run([]string{"status", "-repo", "owner/mod", "-pr", bad}, io.Discard, io.Discard,
			func(...string) ([]byte, error) { t.Fatal("accepted invalid URL"); return nil, nil }); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestNetworkFailureDoesNotAppearSuccessful(t *testing.T) {
	args := []string{"status", "-repo", "owner/mod", "-pr", "https://github.com/owner/mod/pull/42"}
	var out bytes.Buffer
	offline := errors.New("offline")
	err := run(args, &out, io.Discard, func(...string) ([]byte, error) { return nil, offline })
	if !errors.Is(err, offline) || out.Len() != 0 {
		t.Fatalf("printed a status despite failing: %s %v", out.String(), err)
	}
}
