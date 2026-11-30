package jobs

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The other tests read these through the constants, so a mistyped value
// would pass them all; the values themselves are what the runner-job and
// runner-security specs name.
func TestLabelsAndAudiencesUseTheProjectDomain(t *testing.T) {
	assert.Equal(t, "turnip.sh/operation-id", OperationIDLabel)
	assert.Equal(t, "turnip.sh/project", ProjectLabel)
	assert.Equal(t, "turnip.sh", ReportAudience)
	assert.Equal(t, "turnip.sh/clone", CloneAudience)
}
