package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/jobs"
	"github.com/turnip-sh/turnip/internal/lock"
)

func TestNewPluginRegistry_HasHelmfile(t *testing.T) {
	registry := NewPluginRegistry()
	p, ok := registry["helmfile"]
	require.True(t, ok)
	assert.Equal(t, "helmfile", p.Name())
}

// The names reach config.Parse and github.ParseTriggers, whose errors list
// them; sorted, those errors read the same whatever order the map yields.
func TestPluginRegistry_NamesAreSorted(t *testing.T) {
	assert.Equal(t, []string{"helmfile", "pulumi"}, testRegistry().Names())
	assert.Empty(t, PluginRegistry{}.Names())
}

func TestNew_ConstructsOrchestratorWithDefaults(t *testing.T) {
	client := newTestRedisClient(t)
	appAuth, err := github.NewAppAuth(1, []byte(testPEMKey))
	require.NoError(t, err)

	o := New(appAuth, (lock.LockManager)(nil), nil, NewPluginRegistry(), NewCatalog(NewPluginRegistry(), nil), client, true, 3, "turnip-server:9090", "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test", "turnip-runner", defaultAllowedOverrides(), "top-level", []string{MutationRequirementApproved})
	require.NotNil(t, o)
	assert.Equal(t, defaultStartTimeout, o.startTimeout)
	assert.Equal(t, defaultSweepInterval, o.sweepInterval)
	assert.True(t, o.minimizeOutdatedPlanComments)
	assert.Equal(t, "turnip-server:9090", o.runnerServerAddr)
	assert.Equal(t, "turnip-runner", o.runnerServiceAccount)
	assert.Equal(t, []string{MutationRequirementApproved}, o.mutationRequirements, "the Requirement_Set reaches the Orchestrator")
	assert.False(t, o.allowedOverrides[overrideServiceAccount], "the default lets a repository choose nothing an operator owns")
	require.NotNil(t, o.installationClient)
}

// The sweep's hint names the namespace the repository's Secret must be
// in. New takes it from the Jobs client, so the Server cannot be wired
// with a hint that names a different namespace, or none.
func TestNew_RunnerNamespaceComesFromTheJobsClient(t *testing.T) {
	client := newTestRedisClient(t)
	appAuth, err := github.NewAppAuth(1, []byte(testPEMKey))
	require.NoError(t, err)

	jobsClient := jobs.NewClient(fake.NewSimpleClientset(), "turnip-runners")
	o := New(appAuth, (lock.LockManager)(nil), jobsClient, NewPluginRegistry(), NewCatalog(NewPluginRegistry(), nil), client, true, 3, "turnip-server:9090", "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test", "turnip-runner", defaultAllowedOverrides(), "top-level", []string{MutationRequirementApproved})
	assert.Equal(t, "turnip-runners", o.runnerNamespace)
}

// testPEMKey is a throwaway RSA private key, generated solely for this
// test (openssl genrsa -traditional 2048) and used by nothing else —
// valid enough for ghinstallation.NewAppsTransport to parse; its content
// never makes a real request in this test.
const testPEMKey = `-----BEGIN RSA PRIVATE KEY-----
MIIEoQIBAAKCAQEAwLCdxfVzkVnXjFvc3Fnf+69sTo1coO5o+2RvTFqNWpnrfin3
MEh3HI/HLKYOoraKowVCqCG4peSZJFBZzLr0xkoFaeCaCe2blfX/TbJ+T2yVxg5m
m+Yms9TB3xGjnECC1zZ1yUS18tuQmLzPeQ6oO3AlsjXtgwCdd4nY0Z9Lz/epzB2d
/NXC5hYzzjnr4S9IytDtCwHtOmmWA+zrMEQMOmyu3aPLxwp5z+p3K0QvqHFs4Pwq
70c0lg0erOSXpbcC0KyyW/hOLU1H/Jm2KehHD4dUy5/DLqKhAegxmNME/6oZ20wh
EHD9pp+dDSoC/J3xnJcAeu4twpkUCE7UiKeJ8QIDAQABAoH/I2BJlw55KTZVXG+B
HPNjK9IJEGLjnqgmngDSbjIxwXCAy6jouPSU6al757aU+UqKKWPN2RBX1h0iAIi/
89ZfGgh89fNGVIxLBD0loh4jEnHdDX+XVwfqExn8ffe/EfDGFLzq4wi6XtvwsBn5
/T+zozXztcQw1txGDKxCIjocsRF07Bf/ZWLFDDdCGXvTSKz9h0B2VDqMfQFm9mnx
Q7WaqWAK3p7aHOWg7VwTkMjHNEg4GcNgYDrkfzTZCBn22I7GxE0RZehbBgplQItC
1J/YsBqVGYClcX1R7KY8ujR0Kbqw+Haa24wTgdQEZ53fqLxYPcIYfk73uk+tyrMW
JN+RAoGBAPt+4fZuaUCINO5UnOl5Su/QO34jOgtp6W3g1VOFKw2C2AwOxPqMfhq+
ib4gyBCyDoaFYY7eRdAC6CBGwS+808sDvITrWXraYCx0uQ+65XgvZrhiLRueyukB
aJUA0VNg3eaeYiw3JANq8/ufPpFavQ0U66kax470fG47hzMLh551AoGBAMQkG2j5
RXqO+tbSKwkeWq8EKIxsMAl7x4/M8ft2hqWMHmsBujS5MS8BGeUFy/NzVbNAd1SA
FbfDoGSXb68BR1FEWJEfDRqByiTUdl2VwzSp7h4G8VC1OwzlbmQS4AbD7ayz5tJr
iUC+6iLiS/hM22zTXUA30mgjvdZCjGD6nsYNAoGAJ15WWvAvs7Veq8w8/+NH0sCC
/5zeEjlTHCss2bUn5yaLUV/if+IMP32CLGwPRWXKFk681dN/lC9QTPUmeqWRdd8w
3JHG4Q9cLLlc2tSD5UtuRgDAVOmHk+/vghutqOKp+dbjQU6kaZCNft8PuUs9+tVC
iqcxg/RLoinZYSk14p0CgYEAtSvA4cK2KZGeIwV4WPDfxJ9rsOFRscDSwYIF1kdR
8eIuSpsK2x5gTtGOkJw9Gf9jnrIiRzwUU2xwX9n9gEIHFQqzYEC1QtG13TUerCzk
ZWW9G6FAD1OHWs8lm2xP4A/kHs0BnUVVPyfZbyVmFNExMSE/Fk05nZW+CQXpUr7M
H5UCgYA+BJoDPmL3i/UGsE9hbru3jfhVeSQSI3BkT6n9fGQ8A311kPBHNG4Q0OCa
aZ+a58iExkaXwUuJLO2oQ0n0WgyiRG9gOEl/m898Dk0f2X9YRwTXuMWQ0E26fuai
zHNQOwP6Jdq1w3swCK7HOXCS2HYXpWtbEmEgxqwC58FbxhCFhQ==
-----END RSA PRIVATE KEY-----`
