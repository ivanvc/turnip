// Package images holds a repository-wide check that every reference to a
// turnip image names a tag that does not move, and that no former project
// name survives.
//
// Feature: org-images, Decision 7.
package images

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// imageRef finds a turnip image name and the text that follows it.
var imageRef = regexp.MustCompile(`ghcr\.io/turnip-sh/turnip/(?:server|runner):(.*)`)

// untaggedUse is an image run or pulled with no tag at all, which pulls
// latest: a YAML image: field, or a docker pull or docker run command,
// naming one of the images with nothing after it. A name with no tag in
// prose, or as a Kustomize images: entry's name:, is fine.
var untaggedUse = regexp.MustCompile(`(?:image:\s*|docker (?:pull|run)\b[^\n]*?\s)ghcr\.io/turnip-sh/turnip/(?:server|runner)(?:["'\s` + "`" + `]|$)`)

var (
	commitSHA  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	versionTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	tagToken   = regexp.MustCompile(`^[A-Za-z0-9_.-]*`)
	// placeholder is a documentation placeholder in angle brackets.
	placeholder = regexp.MustCompile(`^<[^<>]+>`)
)

// oldNames are former names of the project and its registry.
var oldNames = []string{
	"ghcr.io/ivanvc", "docker.io/ivan/", "github.com/ivanvc/turnip", "turnip.ivan.vc",
}

// excluded reports whether the check skips a file, or skips one old name in
// it. Each exclusion says why.
func excluded(file string) bool {
	switch {
	case strings.HasPrefix(file, "openspec/"):
		// The archive is history, open changes describe the move from the
		// old names, and the main specs keep them until the change is archived.
		return true
	case strings.HasPrefix(file, ".kiro/"):
		// History in Kiro's format.
		return true
	case strings.HasPrefix(file, "test/images/"):
		// This checker's own source, which spells out every former name and
		// every tag it refuses as the cases it is tested against.
		return true
	}
	return false
}

// nameAllowed reports whether an old name is deliberate in a file.
func nameAllowed(file, name string) bool {
	// A test deliberately presents the former audience.
	return file == "internal/runnerauth/authenticator_test.go" && name == "turnip.ivan.vc"
}

// devAllowed reports whether the dev tag is allowed in a file: the kind
// overlay, the Makefile and kind tests build and load a local image.
func devAllowed(file string) bool {
	if strings.HasPrefix(file, "deploy/overlays/kind/") || file == "Makefile" {
		return true
	}
	ok, _ := path.Match("test/load/*_kind_test.go", file)
	return ok
}

// tagOK reports whether the text after "image:" is an allowed tag.
func tagOK(rest, file string) bool {
	if placeholder.MatchString(rest) {
		return true
	}
	if strings.HasPrefix(rest, "$") {
		// A template or shell expression: ${{ ... }}, $TAG, $(TAG).
		return true
	}
	tag := strings.TrimRight(tagToken.FindString(rest), ".")
	switch {
	case tag == "":
		// A colon in prose, with no tag after it.
		return true
	// vX.Y.Z is the documentation's placeholder for a release, as the
	// deployment spec writes it; X is not a digit, so it is never a tag.
	case commitSHA.MatchString(tag), versionTag.MatchString(tag), tag == "pin-a-tag", tag == "vX.Y.Z":
		return true
	case tag == "dev":
		return devAllowed(file)
	}
	return false
}

// check returns a message for each violation in content, which is the text
// of the tracked file at slash path file.
func check(file string, content []byte) []string {
	if excluded(file) {
		return nil
	}
	var out []string
	for i, line := range strings.Split(string(content), "\n") {
		for _, m := range imageRef.FindAllStringSubmatchIndex(line, -1) {
			rest := line[m[2]:m[3]]
			if !tagOK(rest, file) {
				out = append(out, fmt.Sprintf("%s:%d: image reference with a tag that moves or is unknown: %s",
					file, i+1, strings.TrimSpace(line[m[0]:m[1]])))
			}
		}
		if untaggedUse.MatchString(line) {
			out = append(out, fmt.Sprintf("%s:%d: image used with no tag, which pulls latest: %s",
				file, i+1, strings.TrimSpace(line)))
		}
		for _, name := range oldNames {
			if strings.Contains(line, name) && !nameAllowed(file, name) {
				out = append(out, fmt.Sprintf("%s:%d: former name %q", file, i+1, name))
			}
		}
	}
	return out
}

func TestTrackedFilesNameImagesByStableTag(t *testing.T) {
	root, err := filepath.Abs("../..")
	require.NoError(t, err)

	cmd := exec.Command("git", "ls-files", "-z")
	cmd.Dir = root
	listing, err := cmd.Output()
	require.NoError(t, err)

	var problems []string
	for _, file := range strings.Split(string(listing), "\x00") {
		if file == "" || excluded(file) {
			continue
		}
		full := filepath.Join(root, file)
		info, err := os.Lstat(full)
		if err != nil {
			// Tracked but deleted in the working tree.
			continue
		}
		if !info.Mode().IsRegular() {
			continue // symlink or directory (submodule)
		}
		content, err := os.ReadFile(full)
		require.NoError(t, err)
		if bytes.IndexByte(content, 0) >= 0 {
			continue // binary
		}
		problems = append(problems, check(file, content)...)
	}
	assert.Empty(t, problems, "every image reference must use a commit SHA, a version tag or pin-a-tag, and no former name may remain")
}

func TestCheckCatchesWhatItShould(t *testing.T) {
	const (
		server = "ghcr.io/turnip-sh/turnip/server"
		runner = "ghcr.io/turnip-sh/turnip/runner"
	)
	cases := []struct {
		name    string
		file    string
		content string
		fails   bool
	}{
		{"latest", "docs/x.md", "image: " + server + ":latest", true},
		{"main", "docs/x.md", "image: " + server + ":main", true},
		{"short version", "docs/x.md", "image: " + server + ":v0.1", true},
		{"dev in docs", "docs/x.md", runner + ":dev", true},
		{"dev in kind overlay", "deploy/overlays/kind/kustomization.yaml", runner + ":dev", false},
		{"dev in Makefile", "Makefile", runner + ":dev", false},
		{"dev in kind test", "test/load/x_kind_test.go", runner + ":dev", false},
		{"commit sha", "docs/x.md", server + ":0123456789abcdef0123456789abcdef01234567", false},
		{"short sha", "docs/x.md", server + ":0123456789abcdef", true},
		{"version", "docs/x.md", server + ":v0.1.0", false},
		{"pre-release", "docs/x.md", server + ":v0.1.0-rc.1", false},
		{"pin-a-tag", "docs/x.md", server + ":pin-a-tag", false},
		{"placeholder", "docs/x.md", server + ":<commit sha>", false},
		{"release placeholder", "docs/x.md", server + ":vX.Y.Z", false},
		{"image field with no tag", "deploy/x.yaml", "image: " + server, true},
		{"docker pull with no tag", "docs/x.md", "docker pull " + server, true},
		{"docker run with no tag", "docs/x.md", "docker run --rm " + server + " --help", true},
		{"a name in prose", "docs/x.md", "The image " + server + " is the Server.", false},
		{"template", "docs/x.md", "image: " + server + ":${{ github.sha }}", false},
		{"shell variable", "docs/x.md", server + ":$TAG", false},
		{"no tag", "docs/x.md", "name: " + server, false},
		{"former registry", "docs/x.md", "ghcr.io/ivanvc/turnip-server", true},
		{"former repository", "docs/x.md", "github.com/ivanvc/turnip", true},
		{"former audience", "docs/x.md", "turnip.ivan.vc", true},
		{"former audience in its test", "internal/runnerauth/authenticator_test.go", "turnip.ivan.vc", false},
		{"former name in its test is limited", "internal/runnerauth/authenticator_test.go", "docker.io/ivan/x", true},
		{"openspec is excluded", "openspec/changes/x/design.md", server + ":latest", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := check(c.file, []byte("first line\n"+c.content+"\n"))
			if c.fails {
				require.NotEmpty(t, got)
				assert.Contains(t, got[0], c.file+":2:")
			} else {
				assert.Empty(t, got)
			}
		})
	}
}
