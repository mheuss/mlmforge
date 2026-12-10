package networkengine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// viewAgreementEngine is the surface the view-read agreement cases drive.
type viewAgreementEngine interface {
	agreementEngine
	treeReader
}

// assertSameView asserts that two engines answer each view read alike.
func assertSameView(t *testing.T, client, fake viewAgreementEngine) {
	t.Helper()
	ctx := context.Background()
	for _, user := range []string{writerRoot, writerChild, writerOther, writerRemoved, writerAbsentSponsor} {
		want, wantErr := client.GetSubtree(ctx, writerTree, user)
		got, gotErr := fake.GetSubtree(ctx, writerTree, user)
		assert.Equal(t, engineCodeOf(wantErr), engineCodeOf(gotErr), "get_subtree of %s", user)
		assert.Equal(t, want, got, "get_subtree of %s", user)
		for _, depth := range []uint32{0, 1} {
			want, wantErr := client.GetSponsorUpline(ctx, writerTree, user, depth)
			got, gotErr := fake.GetSponsorUpline(ctx, writerTree, user, depth)
			assert.Equal(t, engineCodeOf(wantErr), engineCodeOf(gotErr), "sponsor upline of %s at depth %d", user, depth)
			assert.Equal(t, want, got, "sponsor upline of %s at depth %d", user, depth)
		}
	}
}

func TestFakeWriterEngine_AnswersViewReadsAsTheWorkerDoes(t *testing.T) {
	binary := findWorkerBinary(t)
	ctx := context.Background()
	for name, setup := range map[string]func(*testing.T, agreementEngine){
		"unilevel": agreementChain(treeTypeUnilevel),
		"binary":   agreementChain(treeTypeBinary),
		"matrix":   agreementChain(treeTypeMatrix),
		"empty":    agreementTree(treeTypeMatrix),
		"no tree":  agreementNoTree,
	} {
		t.Run(name, func(t *testing.T) {
			client, err := NewEngineClient(ctx, binary)
			require.NoError(t, err)
			defer func() { _ = client.Stop() }()
			fake := newFakeWriterEngine()
			setup(t, client)
			setup(t, fake)

			assertSameView(t, client, fake)
		})
	}
}
