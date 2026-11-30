package images

import (
	"os"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The release workflow checks its tag's form before anything builds
// (org-images design, Decision 5), in bash. This reads the expression out
// of release.yml and checks it is the same version form this package
// accepts, and that it accepts and refuses the tags it should.
func TestReleaseWorkflowChecksTheVersionForm(t *testing.T) {
	workflow, err := os.ReadFile("../../.github/workflows/release.yml")
	require.NoError(t, err)

	m := regexp.MustCompile(`version_re='([^']+)'`).FindSubmatch(workflow)
	require.NotNil(t, m, "release.yml defines version_re")
	expr := string(m[1])
	assert.Equal(t, versionTag.String(), expr, "release.yml and the reference test agree on a version tag's form")

	// The expression is an ERE for bash's =~; its syntax here is shared by
	// Go's regexp, so Go checks the same strings bash would.
	re := regexp.MustCompile(expr)
	for _, tag := range []string{"v0.1.0", "v10.2.3", "v0.1.0-rc.1"} {
		assert.True(t, re.MatchString(tag), "accepts %s", tag)
	}
	for _, tag := range []string{"v0.1", "v1", "v0.1.0.1", "0.1.0", "v0.1.0-", "v0.1.0+build", "latest", "main"} {
		assert.False(t, re.MatchString(tag), "refuses %s", tag)
	}
}
