package mirror

import _ "embed"

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// eachSpec drops the repo rows under every name the payload lists. The
// payload names one thing under several spellings, as a push names a ref.
func eachSpec() *Spec {
	spec := ingestSpec()
	spec.Events.List[1].Keys = []Set{
		{Field: "owner", From: "repository.owner.login"},
		{Field: "name", Expr: `{{ toJson .payload.repository.spellings }}`, Each: true},
	}
	return spec
}

func putRepoRow(t *testing.T, s *Store, owner, name string) {
	t.Helper()
	res, ok := s.Resource("repo")
	require.True(t, ok)
	require.NoError(t, s.Put(context.Background(), res, Row{"owner": owner, "name": name, "visibility": "public"}, time.Now()))
}

func TestEachKeyDropsTheRowsOfEverySpelling(t *testing.T) {
	spec := eachSpec()
	require.NoError(t, spec.validate())
	in, store := newIngest(t, spec)
	for _, name := range []string{"main", "heads/main", "", "feature"} {
		putRepoRow(t, store, "acme", name)
	}
	putRepoRow(t, store, "other", "main")

	w := deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{
		"spellings": []any{"main", "heads/main", "", "main"},
	}))
	assert.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	assert.Nil(t, repoRow(t, store, "acme", "main"))
	assert.Nil(t, repoRow(t, store, "acme", "heads/main"))
	assert.Nil(t, repoRow(t, store, "acme", ""), "an empty string is a real value, not an absent key")
	assert.NotNil(t, repoRow(t, store, "acme", "feature"), "a spelling the payload does not list stays")
	assert.NotNil(t, repoRow(t, store, "other", "main"), "the fixed key still narrows the drop")
}

// A folded key folds each value, as it folds a single one.
func TestEachKeyFoldsEveryValue(t *testing.T) {
	spec := eachSpec()
	in, store := newIngest(t, spec)
	putRepoRow(t, store, "acme", "widget")

	deliver(t, in, "repository_deleted", repoDelivery("ACME", "x", clockLate, map[string]any{"spellings": []any{"Widget"}}))
	assert.Nil(t, repoRow(t, store, "acme", "widget"))
}

func TestEachKeyWithNoValuesDropsNothing(t *testing.T) {
	in, store := newIngest(t, eachSpec())
	putRepoRow(t, store, "acme", "main")

	w := deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{"spellings": []any{}}))
	assert.Equal(t, http.StatusAccepted, w.Code)
	assert.NotNil(t, repoRow(t, store, "acme", "main"), "an empty list names no row, so it must not widen to the parent")
}

func TestEachKeyThatIsNotAListFailsTheDelivery(t *testing.T) {
	in, store := newIngest(t, eachSpec())
	putRepoRow(t, store, "acme", "main")

	w := deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{"spellings": "main"}))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotNil(t, repoRow(t, store, "acme", "main"))
}

// After the drop the reader refetches, because the freshness under each
// spelling is gone too.
func TestEachKeyForgetsTheFreshnessOfEverySpelling(t *testing.T) {
	spec := eachSpec()
	in, store := newIngest(t, spec)
	res, _ := store.Resource("repo")
	for _, name := range []string{"main", ""} {
		putRepoRow(t, store, "acme", name)
		require.NoError(t, store.RecordFetched(context.Background(), Freshness{
			Kind: "repo", Key: keyString(res, map[string]string{"owner": "acme", "name": name}),
			FetchedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		}))
	}

	deliver(t, in, "repository_deleted", repoDelivery("acme", "x", clockLate, map[string]any{"spellings": []any{"main", ""}}))

	for _, name := range []string{"main", ""} {
		f, err := store.Freshness(context.Background(), "repo", keyString(res, map[string]string{"owner": "acme", "name": name}))
		require.NoError(t, err)
		assert.Nil(t, f, "the freshness of %q is gone", name)
	}
}

func TestValidateEachKeyShape(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Spec)
		want string
	}{
		{"each needs an expr", func(s *Spec) {
			s.Events.List[1].Keys[1] = Set{Field: "name", From: "repository.name", Each: true}
		}, "needs expr="},
		{"one each key only", func(s *Spec) {
			s.Events.List[1].Keys[0] = Set{Field: "owner", Expr: `{{ toJson (list "a") }}`, Each: true}
		}, "at most one"},
		{"a write cannot fan out", func(s *Spec) {
			s.Events.List[0].Keys[1] = Set{Field: "name", Expr: `{{ toJson (list "a") }}`, Each: true}
		}, "only with <invalidate>"},
		{"a conditional invalidate cannot fan out", func(s *Spec) {
			s.Events.List[1].Invalidate.Field = "visibility"
			s.Events.List[1].Invalidate.Differs = "repository.visibility"
		}, "takes no <key each"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := eachSpec()
			tc.edit(spec)
			err := spec.validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestLoadReadsEachOnAnEventKey(t *testing.T) {
	spec, err := ParseSpec([]byte(testLoadReadsEachOnAnEventKeyXml))
	require.NoError(t, err)
	keys := spec.Events.List[0].Keys
	require.Len(t, keys, 2)
	assert.True(t, keys[1].Each)
	assert.False(t, keys[0].Each)
}

//go:embed testdata/test-load-reads-each-on-an-event-key.xml
var testLoadReadsEachOnAnEventKeyXml string
